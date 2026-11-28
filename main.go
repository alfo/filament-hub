// Command filament-hub is a Prusa Connect Local service module. It books what
// every print really used onto its spool in Spoolman: extruded length for a
// Core One, read from the odometer, and AMS remain % for a Bambu printer.
//
// Connect launches it, speaks to it over stdin and stdout, and mounts its
// routes at /api/v1/modules/com.github.aux.alfo.filament-hub/.
package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/alfo/filament-hub/internal/hub"
	"github.com/alfo/filament-hub/internal/spoolman"
	"github.com/prusa3d/prusa-connect/sdk/accessapi"
	"github.com/prusa3d/prusa-connect/sdk/busapi"
	"github.com/prusa3d/prusa-connect/sdk/deviceapi"
	"github.com/prusa3d/prusa-connect/sdk/extension"
	"github.com/prusa3d/prusa-connect/sdk/routesapi"
	"github.com/prusa3d/prusa-connect/sdk/stateapi"
	"github.com/prusa3d/prusa-connect/sdk/wire"
	"github.com/prusa3d/prusa-connect/sdk/wirerpc"
)

const name = "filament-hub"

// version is read from module.yaml, so a build needs no flags to stamp it.
var version = manifestVersion()

//go:embed openapi.json
var openAPI []byte

//go:embed module.yaml
var manifestYAML string

func manifestVersion() string {
	for _, line := range strings.Split(manifestYAML, "\n") {
		if v, ok := strings.CutPrefix(line, "version:"); ok {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}

	return "0.0.0"
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	line, err := wire.Handshake{
		Protocol: wire.ProtocolMajor,
		MinMinor: wire.MinMinor,
		MaxMinor: wire.MaxMinor,
		Address:  wire.StdioAddress,
	}.Line()
	if err != nil {
		return fmt.Errorf("render the handshake: %w", err)
	}
	if _, err = os.Stdout.WriteString(line); err != nil {
		return fmt.Errorf("write the handshake: %w", err)
	}

	methods := wirerpc.Methods{}
	conn, err := wirerpc.NewConn(stdio{}, wirerpc.Options{Role: wirerpc.RoleChild, Methods: methods})
	if err != nil {
		return fmt.Errorf("build the session: %w", err)
	}

	var (
		once    sync.Once
		started = make(chan *hub.Hub, 1)
	)
	routes := &lazyRoutes{ready: make(chan struct{})}

	methods[wirerpc.MethodInfo] = func(context.Context, wirerpc.Call) (any, error) {
		return routesapi.Describe(wirerpc.Info{
			Name:     name,
			Version:  extension.Version(version),
			Contract: wirerpc.Contract,
			Serves:   []wirerpc.Method{wirerpc.MethodConfigure},
		}, openAPI)
	}
	methods[wirerpc.MethodShutdown] = func(context.Context, wirerpc.Call) (any, error) {
		fmt.Fprintf(os.Stderr, "%s was asked to stop\n", name)
		stop()

		return nil, nil
	}
	methods[wirerpc.MethodConfigure] = wirerpc.Configure(func(_ context.Context, set hub.Settings) error {
		if err := set.Validate(); err != nil {
			return err
		}
		once.Do(func() {
			h := hub.New(stateapi.NewClient(conn), deviceapi.NewClient(conn), spoolman.New(set.SpoolmanURL), accessapi.NewClient(conn), set, os.Stderr)
			routes.set(h)
			started <- h
		})

		return nil
	})
	methods[routesapi.MethodServe] = routesapi.Serve(routes)

	go func() {
		select {
		case h := <-started:
			work(ctx, conn, h)
		case <-ctx.Done():
		}
	}()

	fmt.Fprintf(os.Stderr, "%s %s is serving on stdio as pid %d\n", name, version, os.Getpid())
	if err := conn.Serve(ctx); err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("serve: %w", err)
	}

	return nil
}

// work loads the state, reads every printer once, then follows the event
// stream and books what is due, until the host stops the module.
func work(ctx context.Context, conn *wirerpc.Conn, h *hub.Hub) {
	debug := os.Getenv("FILAMENT_HUB_DEBUG") != ""
	for ctx.Err() == nil {
		if err := h.Load(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v; trying again\n", name, err)
			sleep(ctx, 5*time.Second)

			continue
		}

		break
	}
	if err := h.Reconcile(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
	}

	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				h.Tick(ctx)
			}
		}
	}()

	for ctx.Err() == nil {
		// Its own context, so a resync can end the call: Subscribe otherwise
		// waits for the host to finish the stream.
		sub, cancel := context.WithCancel(ctx)
		params := h.Params()
		fmt.Fprintf(os.Stderr, "%s: following the event stream (resuming: %v)\n", name, params.Resume != "")
		err := busapi.Subscribe(sub, conn, params, func(w busapi.Window) error {
			if debug {
				fmt.Fprintf(os.Stderr, "%s: window: %d events, %d telemetry, resync %v\n", name, len(w.Events), len(w.Telemetry), w.Resync)
			}
			err := h.HandleWindow(ctx, w)
			if errors.Is(err, hub.ErrResync) {
				cancel() // ends this subscription; the next starts at the head

				return err
			}
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
			}

			return nil
		})
		cancel()
		if errors.Is(err, hub.ErrResync) {
			continue
		}
		if err != nil && ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "%s: subscribe: %v\n", name, err)
		}
		sleep(ctx, time.Second)
	}
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-time.After(d):
	case <-ctx.Done():
	}
}

type stdio struct{}

func (stdio) Read(p []byte) (int, error)  { return os.Stdin.Read(p) }
func (stdio) Write(p []byte) (int, error) { return os.Stdout.Write(p) }
func (stdio) Close() error                { return os.Stdin.Close() }

// lazyRoutes answers 503 until plugin.configure has built the hub.
type lazyRoutes struct {
	mu    sync.RWMutex
	h     http.Handler
	ready chan struct{}
}

func (l *lazyRoutes) set(h *hub.Hub) {
	l.mu.Lock()
	l.h = h.Routes()
	l.mu.Unlock()
	close(l.ready)
}

func (l *lazyRoutes) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.RLock()
	h := l.h
	l.mu.RUnlock()
	if h == nil {
		w.Header().Set("Retry-After", "2")
		http.Error(w, "starting", http.StatusServiceUnavailable)

		return
	}
	h.ServeHTTP(w, r)
}
