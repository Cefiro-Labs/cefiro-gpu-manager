<script lang="ts">
  import { t } from '../lib/i18n.svelte'
  import Help from './Help.svelte'

  let {
    label,
    unit,
    range,
    help = '',
    value = $bindable(),
  }: { label: string; unit: string; range: { min: number; max: number; default?: number; step?: number }; help?: string; value: number } = $props()
  const id = $props.id()
  const step = $derived(range.step || 1)
  const filled = $derived(range.max > range.min ? (100 * (Math.min(range.max, Math.max(range.min, value)) - range.min)) / (range.max - range.min) : 0)
  type Typing = { currentTarget: HTMLInputElement }
  /** While typing, "2" and "24" on the way to 2400 are not values. */
  function typed({ currentTarget: box }: Typing) {
    const n = box.valueAsNumber
    if (n >= range.min && n <= range.max) value = n
  }
  let before = 0
  /** An empty box gets its value back, and what was typed is brought within the range. */
  function fix({ currentTarget: box }: Typing) {
    const n = box.valueAsNumber
    if (!Number.isNaN(n) && n !== before) value = Math.min(range.max, Math.max(range.min, Math.round(n / step) * step))
    box.value = String(value)
  }
</script>

<div class="slider">
  <div class="helped"><label for={id}><strong>{label}</strong></label>{#if help}<Help about={label} text={help} />{/if}</div>
  <div class="control">
    <input {id} type="range" min={range.min} max={range.max} {step} style:--filled="{filled}%" bind:value />
    <span class="box"><input class="field num" type="number" aria-label={label} min={range.min} max={range.max} {step} {value} onfocus={() => (before = value)} oninput={typed} onblur={fix} /> {unit}</span>
  </div>
  <p class="small muted num">
    {t(`De ${range.min} a ${range.max} ${unit}`, `From ${range.min} to ${range.max} ${unit}`)}{#if range.default !== undefined}{t(`, de fábrica ${range.default}`, `, factory value ${range.default}`)}{/if}
  </p>
</div>

<style>
  .slider {
    display: grid;
    gap: 4px;
  }
  .control {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 136px;
    gap: 16px;
    align-items: center;
  }
  .box {
    display: grid;
    grid-template-columns: 1fr 32px;
    align-items: center;
    gap: 8px;
  }
</style>
