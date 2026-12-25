<script lang="ts">
  import { makeApp, type App } from '$lib/types';
  import { createApp, deployGitHub, errorText, getGitHubInstallations, getGitHubJob, inspectGitHub, preflightGitHub, uninstallGitHub, updateApp,
    type GitHubInspection, type GitHubInstallation, type GitHubInstallRequest, type GitHubPreflight } from '$lib/api';

  let { apps, onclose, oncreated }: {
    apps: App[];
    onclose: () => void;
    oncreated: () => Promise<void>;
  } = $props();

  let repository = $state('');
  let inspection = $state<GitHubInspection | null>(null);
  let file = $state('');
  let service = $state('');
  let project = $state('');
  let appName = $state('');
  let internalPort = $state('');
  let manualPort = $state(false);
  let variables = $state<{ key: string; value: string; required?: boolean; configured?: boolean; secret?: boolean; hint?: string }[]>([]);
  let preflight = $state<GitHubPreflight | null>(null);
  let confirmed = $state(false);
  let busy = $state(false);
  let message = $state('');
  let error = $state('');
  let installedUrl = $state('');
  let installations = $state<GitHubInstallation[]>([]);
  let confirmUninstallExisting = $state(false);
  let reinstallApp = $state<App | null>(null);
  let selectedOption = $derived(inspection?.options.find(option => option.file === file));
  let selectedServiceInfo = $derived(selectedOption?.services.find(option => option.name === service));
  let portOptions = $derived(portCandidates(selectedServiceInfo?.ports ?? []));
  let existingInstallation = $derived(installations.find(item => item.project === project));

  function resetPlan() { preflight = null; confirmed = false; }

  function portCandidates(ports: string[]) {
    const candidates: string[] = [];
    for (const port of ports) {
      const target = port.trim().split(':').at(-1) ?? '';
      const match = target.match(/^(\d+)(?:\/(tcp|udp))?$/i);
      if (!match || match[2]?.toLowerCase() === 'udp') continue;
      const number = Number(match[1]);
      if (number >= 1 && number <= 65535 && !candidates.includes(match[1])) candidates.push(match[1]);
    }
    return candidates;
  }

  function suggestPort(ports: string[]) {
    const candidates = portCandidates(ports);
    manualPort = candidates.length === 0;
    // Multiple ports may include an API, metrics endpoint, or web UI.
    internalPort = candidates.length === 1 ? candidates[0] : '';
  }

  function generateSecret(index: number) {
    const bytes = crypto.getRandomValues(new Uint8Array(32));
    variables[index].value = btoa(String.fromCharCode(...bytes));
    resetPlan();
  }

  function selectFile(value: string) {
    const priorValues = new Map(variables.map(item => [item.key, item.value]));
    file = value;
    service = inspection?.options.find(option => option.file === value)?.services[0]?.name ?? '';
    suggestPort(inspection?.options.find(option => option.file === value)?.services[0]?.ports ?? []);
    variables = (inspection?.options.find(option => option.file === value)?.variables ?? []).map(item => ({ ...item, value: priorValues.get(item.key) ?? '' }));
    resetPlan();
  }

  function selectService(value: string) {
    service = value;
    suggestPort(selectedOption?.services.find(option => option.name === value)?.ports ?? []);
    resetPlan();
  }

  async function inspect() {
    if (busy) return;
    busy = true; error = ''; message = 'Inspecting repository...'; inspection = null; variables = []; reinstallApp = null; resetPlan();
    try {
      const result = await inspectGitHub(repository.trim());
      inspection = result;
      repository = result.repository;
      appName = result.name.replace(/[-_]/g, ' ').replace(/\b\w/g, char => char.toUpperCase());
      project = result.name.toLowerCase().replace(/[^a-z0-9-]/g, '-').replace(/^-+|-+$/g, '').slice(0, 48);
      if (project.length < 2) project = `app-${project}`;
      selectFile(result.options[0]?.file ?? '');
      installations = await getGitHubInstallations();
    } catch (cause) { error = errorText(cause, 'Repository inspection failed.'); }
    finally { busy = false; message = ''; }
  }

  function request(requirePort = false): GitHubInstallRequest {
    if (!inspection || !file || !service) throw new Error('Inspect a repository and select a service.');
    const port = internalPort.trim() ? Number(internalPort) : 0;
    if (!Number.isInteger(port) || port < (requirePort ? 1 : 0) || port > 65535) throw new Error('Enter a valid internal HTTP port.');
    const environment: Record<string, string> = {};
    for (const entry of variables) {
      if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(entry.key)) throw new Error(`Invalid variable name: ${entry.key}`);
      if (entry.required && !entry.configured && !entry.value.trim()) throw new Error(`Fill required variable ${entry.key} before checking compatibility.`);
      if (!entry.value) continue;
      environment[entry.key] = entry.value;
    }
    return { repository: inspection.repository, commit: inspection.commit, project: project.trim(),
      app_name: reinstallApp?.name ?? appName.trim(), file, service, internal_port: port, environment };
  }

  async function verify() {
    if (busy) return;
    busy = true; error = ''; message = 'Checking Compose resources and host ports...'; resetPlan();
    try {
      if (!reinstallApp && apps.some(app => app.name === appName.trim())) throw new Error('An app with this name is already in the catalog. Choose another name or remove the old app first.');
      const result = await preflightGitHub(request());
      if (result.internal_port && !internalPort) internalPort = String(result.internal_port);
      preflight = result;
    }
    catch (cause) { error = errorText(cause, 'Compatibility check failed.'); }
    finally { busy = false; message = ''; }
  }

  async function addCatalogApp(url: string) {
    if (reinstallApp) {
      await updateApp(reinstallApp.name, { ...reinstallApp, url, proxy: true });
      await oncreated();
      onclose();
      return;
    }
    await createApp(makeApp({ name: appName.trim(), url, order: apps.length, min_role: 'admin', proxy: true }));
    await oncreated();
    onclose();
  }

  async function reconnect() {
    if (!existingInstallation || busy) return;
    busy = true; error = ''; message = 'Reconnecting the installation to Muximux...';
    try {
      if (apps.some(app => app.url.replace(/\/$/, '') === existingInstallation.url.replace(/\/$/, ''))) {
        onclose();
        return;
      }
      await addCatalogApp(existingInstallation.url);
    }
    catch (cause) { error = errorText(cause, 'Could not reconnect the installation.'); }
    finally { busy = false; message = ''; }
  }

  async function uninstallExisting() {
    if (!existingInstallation || !confirmUninstallExisting || busy) return;
    busy = true; error = ''; message = 'Stopping and archiving the previous deployment...';
    try {
      const linked = apps.filter(app => app.url.replace(/\/$/, '') === existingInstallation.url.replace(/\/$/, ''));
      if (linked.length > 1 || (linked.length === 1 && linked[0].name !== existingInstallation.app_name)) {
        throw new Error('Other catalog links use this installation. Remove or change those links before reinstalling.');
      }
      await uninstallGitHub(existingInstallation.project);
      reinstallApp = linked[0] ?? null;
      if (reinstallApp) appName = reinstallApp.name;
      installations = await getGitHubInstallations();
      confirmUninstallExisting = false;
      resetPlan();
      message = 'Previous deployment removed. Run the compatibility check to reinstall.';
    } catch (cause) { error = errorText(cause, 'Uninstall failed.'); message = ''; }
    finally { busy = false; }
  }

  async function install() {
    if (busy) return;
    busy = true; error = '';
    try {
      if (!preflight?.plan_hash || !confirmed) throw new Error('Review and confirm the compatibility plan.');
      message = 'Building and starting the Compose project...';
      const job = await deployGitHub({ ...request(true), plan_hash: preflight.plan_hash });
      let url = '';
      for (let attempt = 0; attempt < 600; attempt++) {
        await new Promise(resolve => setTimeout(resolve, 3000));
        const status = await getGitHubJob(job.job_id);
        if (status.state === 'error') throw new Error(status.error || 'Installation failed.');
        if (status.state === 'done') {
          url = status.url ?? '';
          installedUrl = url;
          if (status.warning) throw new Error(status.warning);
          break;
        }
      }
      if (!url) throw new Error('The build is still running. Check the installer on the host.');
      installedUrl = url;
      message = 'Adding the app to Muximux...';
      await addCatalogApp(url);
    } catch (cause) {
      error = errorText(cause, 'Installation failed.');
      if (installedUrl) error += ` The project remains installed at ${installedUrl}; correct the mapping before adding it to Muximux.`;
    } finally { busy = false; message = ''; }
  }
</script>

<div class="fixed inset-0 z-[70] flex items-center justify-center bg-black/60 p-4">
  <div class="bg-bg-surface border border-border rounded-xl shadow-2xl w-full max-w-2xl max-h-[90vh] overflow-y-auto" role="dialog" aria-modal="true" aria-labelledby="github-install-title">
    <div class="flex items-center justify-between p-4 border-b border-border">
      <h3 id="github-install-title" class="text-lg font-semibold text-text-primary">Install from GitHub</h3>
      <button class="btn btn-ghost btn-icon" disabled={busy} aria-label="Close" onclick={onclose}>×</button>
    </div>
    <div class="p-4 space-y-4 text-sm text-text-primary">
      <p class="text-text-muted">Only install repositories you trust. The installer runs their Compose file and can build their Dockerfile on the host.</p>
      <div class="flex gap-2 items-end">
        <label class="flex-1">GitHub repository URL
          <input class="field" type="url" placeholder="https://github.com/owner/repository" bind:value={repository} oninput={() => { inspection = null; resetPlan(); }} />
        </label>
        <button class="btn btn-secondary" disabled={busy || !repository.trim()} onclick={inspect}>Inspect</button>
      </div>
      {#if inspection}
        <p class="text-text-muted break-all">Pinned commit: {inspection.commit}</p>
        <div class="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <label>Compose file
            <select class="field" value={file} onchange={event => selectFile(event.currentTarget.value)}>
              {#each inspection.options as option (option.file)}<option value={option.file}>{option.file}</option>{/each}
            </select>
          </label>
          <label>Web service
            <select class="field" value={service} onchange={event => selectService(event.currentTarget.value)}>
              {#each selectedOption?.services ?? [] as option (option.name)}<option value={option.name}>{option.name}</option>{/each}
            </select>
          </label>
          <label>Installation name <input class="field" bind:value={project} oninput={resetPlan} /></label>
          <label>Internal HTTP port
            {#if portOptions.length > 0}
              <select class="field" value={manualPort ? 'manual' : internalPort} onchange={event => {
                manualPort = event.currentTarget.value === 'manual';
                internalPort = manualPort ? '' : event.currentTarget.value;
                resetPlan();
              }}>
                {#if portOptions.length > 1}<option value="">Detect during compatibility check</option>{/if}
                {#each portOptions as port (port)}<option value={port}>{port}/tcp</option>{/each}
                <option value="manual">Other port...</option>
              </select>
            {/if}
            {#if manualPort || portOptions.length === 0}
              <input class="field" type="number" min="1" max="65535" placeholder="Optional before compatibility check" bind:value={internalPort} oninput={resetPlan} />
            {/if}
          </label>
          <label>App name in Muximux <input class="field" bind:value={appName} disabled={!!reinstallApp} oninput={resetPlan} /></label>
        </div>
        <div class="border border-border rounded-lg p-3 space-y-1">
          <strong>Services in this Compose file</strong>
          {#each selectedOption?.services ?? [] as option (option.name)}
            <p>{option.name} · {option.image} · ports: {option.ports.join(', ') || 'none'}</p>
            {#each option.warnings as warning (warning)}<p class="text-warning">⚠ {warning}</p>{/each}
          {/each}
          {#if portOptions.length > 1}<p class="text-text-muted">Choose the port serving the HTML web UI. Other ports may serve an API or metrics endpoint.</p>
          {:else if portOptions.length === 0}<p class="text-text-muted">No port was declared by Compose or the Dockerfile. You can still check compatibility; a port may be requested afterward.</p>{/if}
        </div>
        <div class="space-y-2">
          <div class="flex items-center justify-between"><strong>Environment variables (.env)</strong><button class="btn btn-secondary btn-sm" onclick={() => { variables = [...variables, { key: '', value: '' }]; resetPlan(); }}>Add variable</button></div>
          {#if selectedOption?.env_files?.length}<p class="text-text-muted">Compose environment files: {selectedOption.env_files.join(', ')}. Entered values are written there before installation.</p>{/if}
          {#if variables.some(item => item.required && !item.configured && !item.value.trim())}<p class="text-warning">Fill required variables before checking compatibility.</p>{/if}
          {#each variables as variable, index (index)}
            <div class="flex gap-2"><input class="field" aria-label={`Variable ${index + 1} name`} placeholder="NAME" bind:value={variable.key} readonly={!!selectedOption?.variables?.some(item => item.key === variable.key)} oninput={resetPlan} /><input class="field" type={variable.secret ? 'password' : 'text'} aria-label={`Value of ${variable.key || `variable ${index + 1}`}`} placeholder={variable.configured ? 'Already set (optional override)' : variable.required ? 'Required' : 'Value'} bind:value={variable.value} oninput={resetPlan} />{#if /SECRET_KEY$/i.test(variable.key)}<button class="btn btn-secondary" onclick={() => generateSecret(index)}>Generate key</button>{/if}<button class="btn btn-secondary" aria-label={`Remove variable ${index + 1}`} onclick={() => { variables = variables.filter((_, i) => i !== index); resetPlan(); }}>×</button></div>
            {#if variable.hint}<p class="text-text-muted">{variable.key}: {variable.hint}</p>{/if}
          {/each}
        </div>
        {#if existingInstallation}
          <div class="border border-border rounded-lg p-3 space-y-2" role="status">
            <strong>An installation with this name already exists</strong>
            <p>{existingInstallation.app_name || existingInstallation.project} · {existingInstallation.url}</p>
            <p class="text-text-muted">The dashboard entry may have been removed while its Compose project kept running.</p>
            <div class="flex gap-2 flex-wrap"><button class="btn btn-secondary" disabled={busy} onclick={reconnect}>Reconnect to dashboard</button><button class="btn btn-secondary" disabled={busy} onclick={() => confirmUninstallExisting = true}>Uninstall before reinstalling</button></div>
            {#if confirmUninstallExisting}<div class="space-y-2"><p>Containers will stop. Local files are archived and are not automatically reconnected on reinstall; named volumes are preserved.</p><button class="btn btn-secondary" onclick={() => confirmUninstallExisting = false}>Cancel</button><button class="btn btn-primary" disabled={busy} onclick={uninstallExisting}>Confirm uninstall</button></div>{/if}
          </div>
        {:else}
          <button class="btn btn-secondary" disabled={busy} onclick={verify}>Check compatibility</button>
        {/if}
        {#if preflight && !existingInstallation}
          <div class="border border-border rounded-lg p-3 space-y-1" role="status">
            <strong>Plan</strong>
            {#if preflight.plan_hash}<p>Internal HTTP port: {preflight.internal_port} · reserved Muximux port: {preflight.gateway_port}</p>{/if}
            <p>{preflight.checks.join(' · ')}</p>
            {#if preflight.needs_port}
              <p>The Compose file was checked. Choose a detected web UI port or enter the port from the app documentation, then check again.</p>
              {#if preflight.port_candidates?.length}
                <select class="field" aria-label="Detected HTTP port" value={internalPort} onchange={event => { internalPort = event.currentTarget.value; confirmed = false; }}><option value="">Choose a web UI port</option>{#each preflight.port_candidates as candidate}<option value={candidate}>{candidate}/tcp</option>{/each}</select>
              {:else}
                <input class="field" type="number" min="1" max="65535" aria-label="HTTP port after check" placeholder="Web UI HTTP port" value={internalPort} oninput={event => { internalPort = event.currentTarget.value; confirmed = false; }} />
              {/if}
            {:else}
              {#each preflight.changes as change (`${change.service}-${change.from}`)}<p>{change.service}: {change.from} → {change.to}</p>{/each}
              {#if preflight.changes.length === 0}<p>No published port conflicts found.</p>{/if}
            {/if}
          </div>
          {#if preflight.plan_hash}<label class="flex gap-2 items-start"><input type="checkbox" bind:checked={confirmed} /> I reviewed the plan and trust this repository.</label>
          <button class="btn btn-primary" disabled={busy || !confirmed} onclick={install}>Install and add app</button>{/if}
        {/if}
      {/if}
      {#if message}<p role="status">{message}</p>{/if}
      {#if error}<p class="text-danger-text" role="alert">{error}</p>{/if}
    </div>
  </div>
</div>

<style>
  .field { display: block; width: 100%; min-width: 0; margin-top: 0.3rem; padding: 0.5rem 0.75rem; border: 1px solid var(--border-input); border-radius: 0.375rem; background: var(--bg-elevated); color: var(--text-primary); }
</style>
