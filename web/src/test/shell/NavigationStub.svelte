<script lang="ts">
  import type { App } from '../../lib/types';
  let { apps, onselect, onlogout, onsettings, onlogs }: {
    apps?: App[];
    onselect?: (app: App, event: MouseEvent) => void;
    onlogout?: () => void;
    onsettings?: () => void;
    onlogs?: () => void;
  } = $props();
</script>
<nav data-testid="nav">
  <button data-testid="logout" onclick={() => onlogout?.()}>logout</button>
  <button data-testid="open-settings" onclick={() => onsettings?.()}>settings</button>
  <button data-testid="open-logs" onclick={() => onlogs?.()}>logs</button>
  {#each apps ?? [] as app (app.name)}
    <button data-testid={'select-' + app.name} onclick={(event) => onselect?.(app, event)}>{app.name}</button>
  {/each}
</nav>
