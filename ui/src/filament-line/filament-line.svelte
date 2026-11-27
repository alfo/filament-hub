<script lang="ts">
  import { onMount } from 'svelte';

  import { heldHost } from '../host';
  import { hubOn } from '../hub';

  interface Props {
    /** The printer this line is about. */
    deviceId: string;
  }

  let { deviceId }: Props = $props();

  const host = heldHost();
  const hub = hubOn(host);
  let line = $state('');

  const read = async () => {
    try {
      line = await hub.line(deviceId, host.signal);
    } catch {
      line = '';
    }
  };

  // The card is redrawn often; the grams left only move when a print is
  // booked, so once a minute is plenty.
  onMount(() => {
    void read();
    const timer = setInterval(() => void read(), 60_000);

    return () => clearInterval(timer);
  });
</script>

{#if line}
  <span class="truncate text-sm text-muted-foreground" data-part="filament-line">{line}</span>
{/if}
