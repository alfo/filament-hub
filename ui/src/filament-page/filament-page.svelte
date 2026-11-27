<script lang="ts">
  import {
    Badge,
    Button,
    Card,
    CardContent,
    CardHeader,
    CardTitle,
    Select,
    SelectContent,
    SelectItem,
    SelectTrigger,
    SelectValue,
  } from '@prusa/connect-ui/primitives';
  import { onMount } from 'svelte';

  import { heldHost } from '../host';
  import { hubOn, type Booking, type Spool, type Status } from '../hub';

  const host = heldHost();
  const t = host.t;
  const hub = hubOn(host);

  let status = $state<Status | undefined>();
  let bookings = $state<Booking[]>([]);
  let spools = $state<Spool[]>([]);
  let picked = $state<Record<string, string>>({});
  let problem = $state('');
  let busy = $state(false);

  const names = $derived(
    Object.fromEntries((status?.devices ?? []).map((d) => [d.id, d.name ?? d.id])),
  );
  const unmatched = $derived(bookings.filter((b) => b.state === 'unmatched'));
  const shadow = $derived(bookings.filter((b) => b.state === 'shadow'));
  const recent = $derived(
    bookings.filter((b) => b.state !== 'unmatched' && b.state !== 'shadow').slice(0, 30),
  );
  const spoolItems = $derived(spools.map((s) => ({ value: String(s.id), label: label(s) })));

  // Spools of one filament look alike, so the Spoolman number and where the
  // spool is kept come first and last.
  function label(s: Spool): string {
    const parts = [`#${String(s.id)} ${s.label}`];
    if (s.remaining_g != null) parts.push(`${String(Math.round(s.remaining_g))} g`);
    if (s.location) parts.push(s.location);

    return parts.join(' · ');
  }

  function amount(b: Booking): string {
    if (b.length_mm) return t('filament.mm', { mm: b.length_mm.toFixed(0) });
    if (b.weight_g) return t('filament.g', { g: b.weight_g.toFixed(1) });
    if (b.percent) return t('filament.percent', { percent: b.percent.toFixed(0) });

    return '—';
  }

  function when(iso: string | undefined): string {
    return iso ? new Date(iso).toLocaleString() : '';
  }

  const read = async () => {
    busy = true;
    problem = '';
    try {
      [status, bookings] = await Promise.all([hub.status(host.signal), hub.bookings(host.signal)]);
      spools = await hub.spools(host.signal).catch(() => []);
    } catch (err) {
      problem = String(err);
    } finally {
      busy = false;
    }
  };

  const assign = async (b: Booking) => {
    const id = Number(picked[b.id]);
    if (!id) return;
    busy = true;
    try {
      await hub.assign(b.id, id);
      await read();
    } catch (err) {
      problem = String(err);
    } finally {
      busy = false;
    }
  };

  onMount(() => {
    void read();
  });
</script>

<section class="flex flex-col gap-4">
  <header class="flex flex-wrap items-center justify-between gap-3">
    <h1 class="text-lg font-semibold">{t('filament.title')}</h1>
    <Button variant="secondary" size="sm" disabled={busy} onclick={() => void read()}>
      {t('filament.refresh')}
    </Button>
  </header>

  <p aria-live="polite" class="text-sm text-destructive-text">
    {problem || (status?.spoolman_error ? t('filament.spoolman_down', { error: status.spoolman_error }) : '')}
  </p>

  <Card>
    <CardHeader><CardTitle>{t('filament.printers')}</CardTitle></CardHeader>
    <CardContent>
      <ul class="flex flex-col gap-2" data-part="printers">
        {#each status?.devices ?? [] as d (d.id)}
          <li class="flex flex-wrap items-center gap-2 border-b border-border pb-2">
            <span class="font-medium">{d.name ?? d.id}</span>
            <Badge variant={d.mode === 'book' ? 'info' : 'secondary'}>
              {d.mode === 'book' ? t('filament.mode_book') : t('filament.mode_shadow')}
            </Badge>
            <span class="text-muted-foreground">{d.line}</span>
          </li>
        {/each}
      </ul>
      {#each status?.open ?? [] as j (j.id)}
        <p class="mt-2 text-sm text-muted-foreground">
          {t('filament.printing', { name: j.name ?? '', printer: names[j.device] ?? j.device, mm: j.mm_so_far.toFixed(0) })}
        </p>
      {/each}
    </CardContent>
  </Card>

  {#if unmatched.length > 0}
    <Card>
      <CardHeader><CardTitle>{t('filament.unmatched')}</CardTitle></CardHeader>
      <CardContent>
        <p class="mb-2 text-sm text-muted-foreground">{t('filament.unmatched_help')}</p>
        <ul class="flex flex-col gap-3" data-part="unmatched">
          {#each unmatched as b (b.id)}
            <li class="flex flex-wrap items-center gap-2">
              <span class="font-medium">{b.job_name}</span>
              <span class="text-muted-foreground">{names[b.device] ?? b.device} · {when(b.ended)} · {amount(b)}</span>
              <Select items={spoolItems} value={picked[b.id] ?? ""} onValueChange={(v: string) => (picked[b.id] = v)}>
                <SelectTrigger class="w-72"><SelectValue placeholder={t('filament.pick')} /></SelectTrigger>
                <SelectContent>
                  {#each spoolItems as item (item.value)}
                    <SelectItem value={item.value} label={item.label}>{item.label}</SelectItem>
                  {/each}
                </SelectContent>
              </Select>
              <Button size="sm" disabled={busy || !picked[b.id]} onclick={() => void assign(b)}>
                {t('filament.book')}
              </Button>
            </li>
          {/each}
        </ul>
      </CardContent>
    </Card>
  {/if}

  <Card>
    <CardHeader><CardTitle>{t('filament.recent')}</CardTitle></CardHeader>
    <CardContent>
      {#if recent.length === 0}
        <p class="text-muted-foreground">{t('filament.none')}</p>
      {:else}
        <ul class="flex flex-col gap-2" data-part="recent">
          {#each recent as b (b.id)}
            <li class="flex flex-wrap items-center gap-2 border-b border-border pb-2">
              <span class="font-medium">{b.job_name}</span>
              <span class="text-muted-foreground">{names[b.device] ?? b.device} · {when(b.ended)} · {b.outcome}</span>
              <span>{amount(b)}</span>
              <Badge variant={b.state === 'sent' ? 'success' : 'warning'}>{t('filament.state_' + b.state)}</Badge>
              <span class="text-sm text-muted-foreground">{b.note}</span>
            </li>
          {/each}
        </ul>
      {/if}
    </CardContent>
  </Card>

  {#if shadow.length > 0}
    <Card>
      <CardHeader><CardTitle>{t('filament.shadow')}</CardTitle></CardHeader>
      <CardContent>
        <p class="mb-2 text-sm text-muted-foreground">{t('filament.shadow_help')}</p>
        <ul class="flex flex-col gap-2" data-part="shadow">
          {#each shadow.slice(0, 30) as b (b.id)}
            <li class="flex flex-wrap items-center gap-2">
              <span class="font-medium">{b.job_name}</span>
              <span class="text-muted-foreground">{when(b.ended)} · {b.tool}</span>
              <span>{amount(b)}</span>
              <span class="text-sm text-muted-foreground">{b.note}</span>
            </li>
          {/each}
        </ul>
      </CardContent>
    </Card>
  {/if}
</section>
