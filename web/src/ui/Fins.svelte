<script lang="ts">
  /** The drawing at the head of a page: the wind of the family, seen through the fins of a heatsink.
   * Without its rings where there are buttons on top. */
  let { rings = true, beside = false }: { rings?: boolean; /** Next to a sentence: it starts where that one can end. */ beside?: boolean } = $props()
  const gap = 10
  const fins = Array.from({ length: 77 }, (_, i) => {
    const x = i * gap + 0.5
    const middle = 60 + 13 * Math.sin(i / 11 + 0.6)
    const half = 25 + 19 * Math.sin(i / 6.5 - 1.1)
    return `M${x} ${(middle - half).toFixed(1)}V${(middle + half).toFixed(1)}`
  }).join('')
</script>

<svg class={{ beside }} viewBox="0 0 761 120" preserveAspectRatio="xMaxYMid slice" fill="none" aria-hidden="true">
  <path d={fins} />
  {#if rings}<g class="rings"><circle cx="530" cy="55" r="46" /><circle cx="530" cy="55" r="96" /><circle cx="530" cy="55" r="146" /></g>
  <circle class="halo" cx="530" cy="55" r="9" /><circle class="dot" cx="530" cy="55" r="5" />{/if}
</svg>

<style>
  svg {
    position: absolute;
    z-index: -1;
    inset: 0 0 0 auto;
    width: 62%;
    height: 100%;
    stroke: var(--accent);
    pointer-events: none;
    mask:
      linear-gradient(to right, transparent 24%, #000 64%, #000 82%, transparent) intersect,
      linear-gradient(transparent, #000 24%);
  }
  .beside {
    width: min(62%, 100% - 56px - 76ch);
  }
  path {
    opacity: 0.26;
  }
  .rings {
    opacity: 0.3;
    stroke-dasharray: 2.4 4.6;
  }
  .halo {
    opacity: 0.35;
  }
  .dot {
    fill: var(--accent);
    stroke: var(--page);
    stroke-width: 2;
  }
  /* Where it would be behind the words. */
  @media (max-width: 1240px) {
    svg {
      display: none;
    }
  }
  @media (forced-colors: active) {
    svg {
      display: none;
    }
  }
</style>
