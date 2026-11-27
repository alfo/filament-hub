<script lang="ts">
  import {
    Badge,
    Button,
    Card,
    CardContent,
    Input,
    Label,
    Select,
    SelectContent,
    SelectItem,
    SelectTrigger,
    SelectValue,
  } from '@prusa/connect-ui/primitives';
  import { onMount } from 'svelte';

  import { heldHost } from '../host';
  import { hubOn, type Spool, type SpoolChange } from '../hub';

  const host = heldHost();
  const t = host.t;
  const hub = hubOn(host);

  let spools = $state<Spool[]>([]);
  let loaded = $state(false);
  let problem = $state('');
  let busy = $state(false);
  let query = $state('');
  let material = $state('all');
  let place = $state('all');
  let sort = $state('remaining');

  type Typed = Event & { currentTarget: HTMLInputElement };

  const ALL = 'all';
  const LOADED = '__loaded';

  const materials = $derived([
    { value: ALL, label: t('spools.all_materials') },
    ...[...new Set(spools.map((s) => s.material).filter((m): m is string => !!m))]
      .sort()
      .map((m) => ({ value: m, label: m })),
  ]);
  const places = $derived([
    { value: ALL, label: t('spools.everywhere') },
    { value: LOADED, label: t('spools.on_a_printer') },
    ...[...new Set(spools.map((s) => s.location).filter((l): l is string => !!l))]
      .sort()
      .map((l) => ({ value: l, label: l })),
  ]);
  const sorts = [
    { value: 'remaining', label: t('spools.sort_remaining') },
    { value: 'name', label: t('spools.sort_name') },
    { value: 'used', label: t('spools.sort_used') },
  ];

  const shown = $derived.by(() => {
    const q = query.trim().toLowerCase();
    const rows = spools.filter((s) => {
      if (material !== ALL && s.material !== material) return false;
      if (place === LOADED && !s.loaded_on) return false;
      if (place !== ALL && place !== LOADED && s.location !== place) return false;
      if (!q) return true;

      return [s.label, s.material, s.location, s.loaded_on, `#${String(s.id)}`]
        .filter(Boolean)
        .some((v) => String(v).toLowerCase().includes(q));
    });
    const by: Record<string, (a: Spool, b: Spool) => number> = {
      remaining: (a, b) => (a.remaining_g ?? Infinity) - (b.remaining_g ?? Infinity),
      name: (a, b) => a.label.localeCompare(b.label),
      used: (a, b) => (b.last_used ?? '').localeCompare(a.last_used ?? ''),
    };

    return rows.sort(by[sort]);
  });

  const totalGrams = $derived(Math.round(shown.reduce((n, s) => n + (s.remaining_g ?? 0), 0)));

  function percent(s: Spool): number | undefined {
    if (s.remaining_g == null || !s.full_g) return undefined;

    return Math.max(0, Math.min(100, (s.remaining_g / s.full_g) * 100));
  }

  function colour(s: Spool): string {
    return s.colour ? `#${s.colour.replace('#', '').slice(0, 6)}` : 'transparent';
  }

  function day(iso: string | undefined): string {
    return iso ? new Date(iso).toLocaleDateString() : '';
  }

  // The spool open for editing, and what the form holds.
  let editing = $state<number | null>(null);
  let draftLocation = $state('');
  let draftGrams = $state('');
  let saving = $state(false);
  let sureArchive = $state(false);
  let editProblem = $state('');

  const knownLocations = $derived(
    [...new Set(spools.map((s) => s.location).filter((l): l is string => !!l))].sort(),
  );

  function open(s: Spool) {
    if (editing === s.id) {
      editing = null;

      return;
    }
    editing = s.id;
    draftLocation = s.location ?? '';
    draftGrams = s.remaining_g == null ? '' : String(Math.round(s.remaining_g));
    sureArchive = false;
    editProblem = '';
  }

  async function change(s: Spool, ch: SpoolChange) {
    saving = true;
    editProblem = '';
    try {
      const next = await hub.editSpool(s.id, ch);
      spools = ch.archived ? spools.filter((x) => x.id !== s.id) : spools.map((x) => (x.id === s.id ? next : x));
      editing = null;
    } catch (err) {
      editProblem = t('spools.edit_failed', { error: String(err) });
    } finally {
      saving = false;
    }
  }

  function save(e: SubmitEvent, s: Spool) {
    e.preventDefault();
    const ch: SpoolChange = {};
    if (draftLocation.trim() !== (s.location ?? '')) ch.location = draftLocation.trim();
    if (draftGrams.trim() !== '') {
      const g = Number(draftGrams);
      if (!Number.isFinite(g) || g < 0) {
        editProblem = t('spools.grams_invalid');

        return;
      }
      if (s.remaining_g == null || Math.round(s.remaining_g) !== Math.round(g)) ch.remaining_g = g;
    }
    if (Object.keys(ch).length === 0) {
      editing = null;

      return;
    }
    void change(s, ch);
  }

  function archive(s: Spool) {
    if (!sureArchive) {
      sureArchive = true;

      return;
    }
    void change(s, { archived: true });
  }

  const read = async () => {
    busy = true;
    problem = '';
    try {
      spools = await hub.spools(host.signal);
      loaded = true;
    } catch (err) {
      problem = t('spools.spoolman_down', { error: String(err) });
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
    <h1 class="text-lg font-semibold">{t('spools.title')}</h1>
    <Button variant="secondary" size="sm" disabled={busy} onclick={() => void read()}>
      {t('spools.refresh')}
    </Button>
  </header>

  <div class="flex flex-wrap items-center gap-2" data-part="filters">
    <Input
      class="w-64"
      placeholder={t('spools.search')}
      value={query}
      oninput={(e: Typed) => (query = e.currentTarget.value)}
    />
    <Select items={materials} value={material} onValueChange={(v: string) => (material = v)}>
      <SelectTrigger class="w-44"><SelectValue /></SelectTrigger>
      <SelectContent>
        {#each materials as item (item.value)}
          <SelectItem value={item.value} label={item.label}>{item.label}</SelectItem>
        {/each}
      </SelectContent>
    </Select>
    <Select items={places} value={place} onValueChange={(v: string) => (place = v)}>
      <SelectTrigger class="w-48"><SelectValue /></SelectTrigger>
      <SelectContent>
        {#each places as item (item.value)}
          <SelectItem value={item.value} label={item.label}>{item.label}</SelectItem>
        {/each}
      </SelectContent>
    </Select>
    <Select items={sorts} value={sort} onValueChange={(v: string) => (sort = v)}>
      <SelectTrigger class="w-48"><SelectValue /></SelectTrigger>
      <SelectContent>
        {#each sorts as item (item.value)}
          <SelectItem value={item.value} label={item.label}>{item.label}</SelectItem>
        {/each}
      </SelectContent>
    </Select>
    <span class="text-sm text-muted-foreground">
      {t('spools.count', { count: shown.length, grams: totalGrams })}
    </span>
  </div>

  <p aria-live="polite" class="text-sm text-destructive-text">{problem}</p>

  <Card>
    <CardContent>
      {#if !loaded && !problem}
        <p class="text-muted-foreground">{t('spools.reading')}</p>
      {:else if shown.length === 0}
        <p class="text-muted-foreground">{t('spools.none')}</p>
      {:else}
        <datalist id="spool-locations">
          {#each knownLocations as l (l)}
            <option value={l}></option>
          {/each}
        </datalist>
        <ul class="flex flex-col" data-part="spools">
          {#each shown as s (s.id)}
            {@const p = percent(s)}
            <li class="flex flex-col border-b border-border">
              <div class="flex items-center gap-3 py-2">
                <span
                  class="size-5 shrink-0 rounded-full border border-border"
                  style:background-color={colour(s)}
                  aria-hidden="true"
                ></span>
                <div class="flex min-w-0 flex-1 flex-col">
                  <span class="truncate font-medium">{s.label}</span>
                  <span class="flex min-w-0 items-center gap-2 text-sm text-muted-foreground">
                    <span class="truncate">
                      #{s.id}{s.material ? ` · ${s.material}` : ''}{s.location ? ` · ${s.location}` : ''}
                    </span>
                    {#if !s.tagged}
                      <Badge variant="secondary">{t('spools.no_tag')}</Badge>
                    {/if}
                  </span>
                  {#if s.loaded_on}
                    <span class="truncate text-sm font-medium text-primary">
                      {t('spools.loaded_on', { printer: s.loaded_on })}
                    </span>
                  {/if}
                </div>
                <div class="flex w-36 shrink-0 flex-col gap-1">
                  <span class="text-sm">
                    {s.remaining_g == null ? '—' : t('spools.grams_left', { grams: Math.round(s.remaining_g) })}
                  </span>
                  {#if p != null}
                    <div class="h-1.5 w-full rounded-full bg-muted">
                      <div
                        class="h-1.5 rounded-full {p < 15 ? 'bg-destructive' : 'bg-primary'}"
                        style:width="{p}%"
                      ></div>
                    </div>
                  {/if}
                </div>
                <span class="w-30 shrink-0 text-right text-sm text-muted-foreground">
                  {s.last_used ? t('spools.last_used', { day: day(s.last_used) }) : t('spools.never')}
                </span>
                <Button
                  variant="ghost"
                  size="sm"
                  aria-expanded={editing === s.id}
                  aria-label={t('spools.edit_named', { name: s.label })}
                  onclick={() => open(s)}
                >
                  {t('spools.edit')}
                </Button>
              </div>
              {#if editing === s.id}
                <form class="flex flex-wrap items-end gap-3 pb-3 pl-8" data-part="edit" onsubmit={(e) => save(e, s)}>
                  <div class="flex flex-col gap-1.5">
                    <Label for="spool-{s.id}-location">{t('spools.location')}</Label>
                    <Input
                      id="spool-{s.id}-location"
                      class="w-48"
                      list="spool-locations"
                      maxlength={200}
                      value={draftLocation}
                      oninput={(e: Typed) => (draftLocation = e.currentTarget.value)}
                    />
                  </div>
                  <div class="flex flex-col gap-1.5">
                    <Label for="spool-{s.id}-grams">{t('spools.grams_left_label')}</Label>
                    <Input
                      id="spool-{s.id}-grams"
                      class="w-28"
                      type="number"
                      min="0"
                      step="1"
                      inputmode="numeric"
                      disabled={!s.full_g}
                      value={draftGrams}
                      oninput={(e: Typed) => (draftGrams = e.currentTarget.value)}
                    />
                  </div>
                  <Button type="submit" size="sm" disabled={saving}>{t('spools.save')}</Button>
                  <Button type="button" variant="ghost" size="sm" disabled={saving} onclick={() => (editing = null)}>
                    {t('spools.cancel')}
                  </Button>
                  <Button
                    type="button"
                    variant="destructive"
                    size="sm"
                    class="ml-auto"
                    disabled={saving}
                    onclick={() => archive(s)}
                  >
                    {sureArchive ? t('spools.archive_sure') : t('spools.archive')}
                  </Button>
                  {#if !s.full_g}
                    <p class="w-full text-sm text-muted-foreground">{t('spools.no_full_weight')}</p>
                  {/if}
                  {#if editProblem}
                    <p aria-live="polite" class="w-full text-sm text-destructive-text">{editProblem}</p>
                  {/if}
                </form>
              {/if}
            </li>
          {/each}
        </ul>
      {/if}
    </CardContent>
  </Card>
</section>
