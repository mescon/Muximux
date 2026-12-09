<script lang="ts">
  import { onMount, onDestroy } from 'svelte';
  import { SvelteSet } from 'svelte/reactivity';
  import Navigation from './components/Navigation.svelte';
  import AppFrame from './components/AppFrame.svelte';
  import Splash from './components/Splash.svelte';
  import Login from './components/Login.svelte';
  import { Toaster } from 'svelte-sonner';
  import Announcer from './components/Announcer.svelte';
  import ErrorState from './components/ErrorState.svelte';
  import { wantsNewTab } from './lib/appOpen';
  import { getEffectiveUrl, type App, type Config, type NavigationConfig, type Group, type ThemeConfig } from './lib/types';
  import { ApiError, fetchConfig, saveConfig, submitSetup, fetchSystemInfo, fireAppAction } from './lib/api';
  import { slugify } from './lib/slug';
  import { toasts } from './lib/toastStore';
  import { restartHealthPolling, stopHealthPolling } from './lib/healthStore';
  import { connect as connectWs, disconnect as disconnectWs, on as onWsEvent, onReconnect, connectionState } from './lib/websocketStore';
  import { refreshDockerState } from './lib/dockerStateStore';
  import { applyConfigToShell, applyServerConfig, settingsAllowHashChange, reapplyDeferredPrefs, type ShellState, type ShellActions, type ApplyDeps } from './lib/configSync';
  import { initLogStore } from './lib/logStore';
  import { get } from 'svelte/store';
  import { authState, checkAuthStatus, isAuthenticated, isAdmin, setupRequired } from './lib/authStore';
  import { clearResumeHash, installSessionGuard, markSessionOk, onSessionEnded, restoreResumeHash, runWithSession, startProviderRecheck } from './lib/sessionGuard';
  import { mergeOnboardingResult } from './lib/onboardingStore';
  import { initTheme, setTheme, syncFromConfig, loadCustomThemesFromServer, isDarkTheme } from './lib/themeStore';
  import { isFullscreen, toggleFullscreen, exitFullscreen } from './lib/fullscreenStore';
  import { createSwipeHandlers, isMobileViewport, type SwipeResult } from './lib/useSwipe';
  import { findAction, initKeybindings, type KeyAction } from './lib/keybindingsStore';
  import { initDebug, debug } from './lib/debug';
  import { syncFaviconsWithTheme, setAppFavicon } from './lib/favicon';
  import { resolveIconUrl } from './lib/iconUrl';
  import { safeColor } from './lib/safeColor';
  import { installNotificationBridge } from './lib/notificationBridge';
  import { installNavigationBridge } from './lib/navigationBridge';
  import { applyFrameLink, reportFramedLoad, restoreFrame } from './lib/framedLoad';
  import { applyHashPaths, parseHashRoute } from './lib/hashRoute';
  import { NAV_STATE, OVERLAY_STATE, isOverlayEntry } from './lib/navHistory';
  import { applyLinkHash, applyNavigate, consumeDeepLink, deepLinkKey, installFramePaneTracker, isFrameVisible, layoutHash, type DeepLinks } from './lib/linkNavigation';
  import { applyConfigLocale } from './lib/localeStore';
  import * as m from '$lib/paraglide/messages.js';
  import { splitState, enableSplit, disableSplit, setActivePanel, setPanelApp, updateDividerPosition, resetSplit } from './lib/splitStore.svelte';
  import SplitDivider from './components/SplitDivider.svelte';

  let config = $state<Config | null>(null);
  let apps = $state<App[]>([]);
  let currentApp = $derived(splitState.panels[splitState.activePanel]);
  let showSplash = $state(true);
  let showSettings = $state(false);
  let settingsInitialTab = $state<'general' | 'apps' | 'theme' | 'keybindings' | 'security' | 'about'>('general');
  // Deep-link into an app's edit modal (right-click on a nav icon, #407)
  let settingsEditAppName = $state<string | null>(null);
  // Settings can be closed through several paths besides its onclose prop
  // (Escape, keybinding toggle, gear toggle, navigateHome, popstate), so the
  // deep-link state is cleared reactively whenever it closes -- a stale
  // initialEditAppName would otherwise reopen the edit modal on the next,
  // unrelated Settings open.
  $effect(() => {
    if (!showSettings) {
      settingsInitialTab = 'general';
      settingsEditAppName = null;
    }
  });
  // eslint-disable-next-line @typescript-eslint/no-explicit-any -- dynamic imports lose component typing
  type LazyComponent = any;
  let settingsRef = $state<LazyComponent>(undefined);
  let showShortcuts = $state(false);
  let showCommandPalette = $state(false);
  let showLogs = $state(false);

  // Lazy-loaded components (code splitting)
  let SettingsComponent = $state<LazyComponent>(null);
  let ShortcutsHelpComponent = $state<LazyComponent>(null);
  let CommandPaletteComponent = $state<LazyComponent>(null);
  let OnboardingWizardComponent = $state<LazyComponent>(null);
  let LogsComponent = $state<LazyComponent>(null);

  async function loadSettings() {
    if (!SettingsComponent) SettingsComponent = (await import('./components/Settings.svelte')).default;
  }
  async function loadShortcutsHelp() {
    if (!ShortcutsHelpComponent) ShortcutsHelpComponent = (await import('./components/ShortcutsHelp.svelte')).default;
  }
  async function loadCommandPalette() {
    if (!CommandPaletteComponent) CommandPaletteComponent = (await import('./components/CommandPalette.svelte')).default;
  }
  async function loadOnboardingWizard() {
    if (!OnboardingWizardComponent) OnboardingWizardComponent = (await import('./components/OnboardingWizard.svelte')).default;
  }
  async function loadLogs() {
    if (!LogsComponent) LogsComponent = (await import('./components/Logs.svelte')).default;
  }
  let loading = $state(true);
  let error = $state<string | null>(null);

  // http_action dispatch state. firingApps tracks in-flight fires so a
  // triple-click can't trigger three webhooks. pendingConfirm is the
  // app awaiting confirmation through ConfirmActionModal.
  const firingApps = new SvelteSet<string>();
  let pendingConfirm = $state<App | null>(null);

  // WebSocket connection toast tracking
  let unsubWs: (() => void) | null = null;

  // Iframe caching: track which apps the user has visited so their iframes stay alive
  let visitedAppNames = new SvelteSet<string>();
  let visitedApps = $derived(apps.filter(a => visitedAppNames.has(a.name)));

  let visitedOrder: string[] = []; // LRU order — most recent at end

  // Pending deep links from the navigation bridge, keyed `${pane}:${app.name}`.
  // A new seq makes that pane's AppFrame navigate even to the same URL; the
  // frame reports when it used one so it is dropped (see linkNavigation.ts).
  let deepLinks = $state<DeepLinks>({});

  function trackVisit(appName: string) {
    // Move to end of LRU list
    visitedOrder = visitedOrder.filter(n => n !== appName);
    visitedOrder.push(appName);
    visitedAppNames.add(appName);

    // Evict oldest if over limit
    const limit = config?.navigation.max_open_tabs || 0;
    if (limit > 0) {
      while (visitedOrder.length > limit) {
        const oldest = visitedOrder.shift()!;
        // Don't evict currently visible apps (in any split panel)
        if (splitState.panels[0]?.name === oldest || splitState.panels[1]?.name === oldest) {
          visitedOrder.push(oldest); // Put back
          break; // Can't evict without removing visible apps
        }
        visitedAppNames.delete(oldest);
      }
    }
  }

  // Toast position adapts to navigation position to avoid overlay
  let toastPosition = $derived.by(() => {
    if (isMobile) return 'top-right' as const;  // avoid FAB overlap
    const pos = config?.navigation?.position;
    if (pos === 'bottom') return 'top-right' as const;
    if (pos === 'right') return 'bottom-left' as const;
    return 'bottom-right' as const;
  });

  // Auth state
  let authRequired = $state(false);
  let authChecked = $state(false);

  // Onboarding state
  // The wizard opens only during setup, so while it is shown the setup flow
  // is in progress even after submitSetup lowered $setupRequired (a failed
  // config save keeps it open with the setup-time restrictions).
  let showOnboarding = $state(false);
  // True once submitSetup succeeded (or answered 409, setup already done):
  // a retry after a failed config save goes straight to the save.
  let setupSubmitted = $state(false);

  // Version info (fetched after auth)
  let appVersion = $state('');

  // Cleanup handle for the notification bridge listener
  let bridgeCleanup: (() => void) | null = null;
  let removeFramePaneTracker: (() => void) | null = null;

  /**
   * Resolve template variables in the dashboard title.
   * Supported: %title%, %url%, %group%, %version%
   * When a variable resolves to empty, surrounding separators are cleaned up.
   */
  function resolveTitle(template: string): string {
    if (!template) return 'Muximux';

    let appTitle: string;
    if (showLogs) {
      // Logs covers the app view; the app keeps its panel underneath.
      appTitle = '';
    } else if (splitState.enabled) {
      const left = splitState.panels[0]?.name || m.common_select();
      const right = splitState.panels[1]?.name || m.common_select();
      appTitle = `${left} :: ${right}`;
    } else if (currentApp) {
      appTitle = currentApp.name;
    } else {
      appTitle = showSplash ? m.common_overview() : '';
    }

    // Replace other variables first (may be empty), then clean up separators
    // before inserting %title% (which may contain :: in split mode).
    let result = template
      .replaceAll('%url%', currentApp?.url || '')
      .replaceAll('%group%', currentApp?.group || '')
      .replaceAll('%version%', appVersion);

    // Clean up dangling separators around empty non-title values
    result = result.replaceAll(/\s*[—–\-|:]\s*(?=[—–\-|:\s]*$)/g, '');
    result = result.replaceAll(/\s*[—–\-|:]\s*[—–\-|:]\s*/g, ' — ');

    // Insert title last so :: in split titles isn't mangled by cleanup
    if (appTitle) {
      result = result.replaceAll('%title%', appTitle);
    } else {
      result = result.replaceAll('%title%', '');
      result = result.replaceAll(/^\s*[—–\-|:]\s*/g, '');
      result = result.replaceAll(/\s*[—–\-|:]\s*$/g, '');
    }
    return result.trim() || 'Muximux';
  }

  // Dynamic tab branding (#407): when navigation.dynamic_tab_branding is on,
  // the browser tab reflects the active app -- name in the title, app icon
  // as the favicon. Splash/settings/logs views restore the defaults.
  let brandedApp = $derived.by(() => {
    if (!config?.navigation?.dynamic_tab_branding) return null;
    if (showSplash || showSettings || showLogs) return null;
    return currentApp ?? null;
  });

  let tabTitle = $derived.by(() => {
    const base = resolveTitle(config?.title || 'Muximux');
    // If the operator's title template already places the app via %title%,
    // resolveTitle covers it -- don't prefix the name twice.
    if (brandedApp && !(config?.title || '').includes('%title%')) {
      return `${brandedApp.name} - ${base}`;
    }
    return base;
  });

  $effect(() => {
    if (brandedApp) {
      // Lucide icons are monochrome; tint them with the app colour (neutral
      // grey fallback) so they stay visible on dark tab strips. A null icon
      // URL (letter-fallback apps) keeps the default favicon.
      const tint = brandedApp.icon?.type === 'lucide'
        ? (safeColor(brandedApp.color) || '#9ca3af')
        : undefined;
      void setAppFavicon(resolveIconUrl(brandedApp.icon), tint);
    } else {
      void setAppFavicon(null);
    }
  });

  // Hash clearing is handled explicitly by navigateHome() and clearHash().
  // No reactive $effect needed — all "go home" code paths call clearHash() directly.

  // Mobile swipe state
  let isMobile = $state(false);
  let mainContentElement = $state<HTMLElement | undefined>(undefined);

  // Computed layout properties — force floating nav on mobile
  let navPosition = $derived(isMobile ? 'floating' : (config?.navigation.position || 'top'));
  let isHorizontalLayout = $derived(navPosition === 'left' || navPosition === 'right');


  function showDefaultApp() {
    // Hash deep-link takes priority (e.g. /#Plex)
    if (selectAppFromHash()) return;
    if (!config || config.navigation.show_splash_on_startup) return;
    const defaultApp = apps.find(app => app.default);
    if (defaultApp) {
      selectApp(defaultApp, undefined, false);
    }
  }

  function startServices() {
    if (!config) return;
    restartHealthPolling(config.health);
    connectWs();
    // /api/logs/recent is admin-only because the ring buffer carries
    // audit lines, panic stacks, and full client IPs. Only init the
    // log store when the current user is an admin so non-admin
    // sessions don't get a noisy 403 in their console.
    if (get(isAdmin)) {
      initLogStore();
    }
  }

  // Swipe gesture handlers for app switching on mobile
  function handleAppSwipe(result: SwipeResult) {
    if (!isMobile || !currentApp || showSplash || !result.direction) return;
    if (result.direction !== 'left' && result.direction !== 'right') return;

    const currentIndex = apps.findIndex(a => a.name === currentApp?.name);
    if (currentIndex === -1) return;

    let nextIndex: number;
    if (result.direction === 'left') {
      // Swipe left = next app
      nextIndex = (currentIndex + 1) % apps.length;
    } else {
      // Swipe right = previous app
      nextIndex = (currentIndex - 1 + apps.length) % apps.length;
    }

    selectApp(apps[nextIndex]);
  }

  const swipeHandlers = createSwipeHandlers(handleAppSwipe, undefined, {
    threshold: 60,
    maxDuration: 400,
    minVelocity: 0.25,
  });

  // Live view of the shell for configSync: getters, so a refetch that
  // resolves later still sees the current panels and dialogs.
  function shellState(): ShellState {
    return {
      get config() { return config; },
      get apps() { return apps; },
      get panels() { return splitState.panels; },
      get showLogs() { return showLogs; },
      get showSettings() { return showSettings; },
      visited: visitedAppNames,
    };
  }
  // Set when the config changed while Settings was open: theme, keybindings
  // and locale were left to the dialog and must be applied if it closes
  // without saving.
  let prefsDeferred = false;
  const shellActions: ShellActions = {
    setConfig: (c) => {
      config = c;
      apps = c.apps;
      if (showSettings) prefsDeferred = true;
    },
    clearPanel: (i) => { splitState.panels[i] = null; },
    showSplash: () => { resetSplit(); showSplash = true; },
  };
  const shellDeps: ApplyDeps = {
    syncTheme: syncFromConfig,
    initKeybindings,
    restartHealth: restartHealthPolling,
    applyLocale: applyConfigLocale,
  };

  function resyncConfig() {
    void applyServerConfig(fetchConfig, shellState(), shellActions, shellDeps);
  }

  // config_updated carries no payload: refetch GET /api/config (filtered
  // for this user's role) and apply it. A reconnect may have missed pushes
  // and docker events, so it resyncs both. Registered once, from the mount
  // path or after a later login.
  let liveSyncRegistered = false;
  function registerLiveSync() {
    if (liveSyncRegistered) return;
    liveSyncRegistered = true;
    onWsEvent('config_updated', () => resyncConfig());
    onReconnect(() => {
      resyncConfig();
      void refreshDockerState();
    });
  }

  onMount(async () => {
    // Muximux loaded inside an iframe: a link in an app without
    // target="_top", or browser back navigating the iframe to "/" which
    // serves the SPA shell. Never start; hand a link's hash to the shell
    // (framedLoad.ts). Proxied apps won't trigger this because their
    // interceptor overrides window.top to equal window, so self === top.
    if (window.self !== window.top) {
      console.warn('[Muximux] Blocked nested iframe loading');
      document.body.textContent = '';
      reportFramedLoad();
      return;
    }

    // Initialize debug logging (must come before other inits)
    initDebug();

    // Back from a sign-in round trip: put the app route back (#554).
    restoreResumeHash();

    // Initialize theme system
    initTheme();

    // Sync all favicons (tab icon, apple-touch-icon, manifest, theme-color)
    // with the current theme's --accent-primary, and re-sync on theme changes.
    syncFaviconsWithTheme();
    const faviconObserver = new MutationObserver(() => syncFaviconsWithTheme());
    faviconObserver.observe(document.documentElement, { attributes: true, attributeFilter: ['style', 'data-theme', 'class'] });

    // Register service worker for offline asset caching
    if ('serviceWorker' in navigator) {
      navigator.serviceWorker.register('./sw.js').catch(() => {});
    }

    // Check if mobile viewport
    isMobile = isMobileViewport();
    let resizeTimer: ReturnType<typeof setTimeout>;
    const handleResize = () => { clearTimeout(resizeTimer); resizeTimer = setTimeout(() => { isMobile = isMobileViewport(); }, 100); };
    window.addEventListener('resize', handleResize);

    // Auto-switch active split panel when the user clicks inside an iframe.
    removeFramePaneTracker = installFramePaneTracker((panel) => {
      if (splitState.enabled) setActivePanel(panel);
    });

    // Notification bridge: embedded apps with allow_notifications can
    // postMessage Muximux to show browser notifications.
    const removeNotificationBridge = installNotificationBridge({
      getApps: () => apps,
      onActivate: (app) => selectApp(app),
      baseUrl: (globalThis as unknown as Record<string, string>).__MUXIMUX_BASE__ || '',
    });
    // Navigation bridge: embedded apps with allow_navigation can
    // postMessage Muximux to switch to another app (optionally a deep link).
    const removeNavigationBridge = installNavigationBridge({
      getApps: () => apps,
      isFrameVisible: frameVisible,
      onNavigate: (req) => navigateFromApp(req),
      onFrameLink: async (req) => {
        await restoreFrame(req.senderFrame, req.sender, req.pushed);
        // The wait can take seconds: skip the switch if the user moved on or
        // the app lost allow_navigation in the meantime.
        const sender = apps.find(a => a.name === req.sender.name);
        if (!sender?.allow_navigation || !frameVisible(req.senderFrame)) return;
        applyFrameLink(req, apps, {
          navigate: navigateFromApp,
          setHash: (hash) => { location.hash = hash; },
          baseUrl: baseUrl(),
        });
      },
      baseUrl: baseUrl(),
    });
    // Session guard (#554): re-check the session on resume and react when
    // it has ended, signing in again in this window, not in an app frame.
    onSessionEnded(handleSessionEnded);
    const removeSessionGuard = installSessionGuard();
    bridgeCleanup = () => { removeNotificationBridge(); removeNavigationBridge(); removeSessionGuard(); };

    // Tag the initial history entry as Muximux's own so Back/Forward onto it
    // takes the traversal path in the hashchange handler below.
    history.replaceState(NAV_STATE, '', location.href);

    // Handle browser back/forward with hash-based app routing.
    // Sync currentNavHash BEFORE calling selectAppFromHash so that the
    // selectApp → updateHash chain sees matching hashes and uses
    // replaceState (avoiding a duplicate pushState entry).
    // While Settings is open, any other hash (back to an app, a cleared
    // hash) goes through its unsaved-changes prompt first. If Settings stays
    // open (prompt or a save in flight), nothing else changes and its hash
    // is put back (replaceState fires no hashchange, so this does not loop).
    window.addEventListener('popstate', () => {
      if (!overlaySteppingBack) return;
      overlaySteppingBack = false;
      // popstate and hashchange of one traversal fire in the same task.
      skipNextHashChange = true;
      setTimeout(() => { skipNextHashChange = false; }, 0);
      syncEntryToView();
    });
    window.addEventListener('hashchange', () => {
      if (skipNextHashChange) { skipNextHashChange = false; return; }
      if (!settingsAllowHashChange(location.hash, showSettings, closeSettings)) {
        history.replaceState(NAV_STATE, '', '#settings');
        currentNavHash = '#settings';
        return;
      }
      if (location.hash) {
        // Entries Muximux created are tagged; an untagged one came from a
        // link click (or a typed hash) rather than Back/Forward.
        currentNavHash = location.hash;
        const entryState = history.state;
        runWithSession(() => selectAppFromHash(entryState));
      } else {
        // Hash cleared (e.g. navigating to /): go home.
        currentNavHash = '';
        showLogs = false;
        if (splitState.panels[0] || splitState.panels[1]) resetSplit();
        showSplash = true;
      }
    });

    // First check auth status
    await checkAuthStatus();
    if (get(isAuthenticated)) {
      markSessionOk();
      // Back from an SSO sign-in that started on /login (the server sends
      // unauthenticated requests there): show the dashboard's own path.
      if (location.pathname.endsWith('/login')) {
        const base = location.pathname.replace(/\/login$/, '') || '/';
        history.replaceState(history.state, '', base + location.hash);
      }
      // auth.oidc.revalidate_after: the provider has not vouched for this
      // session in a while. The silent round trip reloads the page.
      if (get(authState).revalidate && startProviderRecheck()) return;
    }
    authChecked = true;

    // If setup is needed, go straight to unified wizard
    if (get(setupRequired)) {
      await loadOnboardingWizard();
      showOnboarding = true;
      loading = false;
      return;
    }

    // Note: the auth-method transition (enabling built-in auth from Settings)
    // now logs in before reloading, so there is no stored-credential
    // auto-login step here anymore -- the session cookie already carries the
    // authenticated session across the reload.

    // Try to load config (will 401 if auth required and not logged in)
    try {
      config = await fetchConfig();
      apps = config.apps;
      debug('config', 'loaded', { apps: apps.length, auth: config.auth?.method, health: config.health?.interval });
      authRequired = config.auth?.method !== 'none' && config.auth?.method !== undefined;

      // Sync theme from server config (keeps localStorage in sync across browsers)
      if (config.theme) {
        syncFromConfig(config.theme);
      }

      // Sync locale from server config (may trigger reload if different from localStorage)
      if (applyConfigLocale(config.language)) return; // reload will re-run onMount

      // Inject PWA manifest now that auth has passed — deferred from index.html
      // so forward-auth proxies don't redirect the manifest fetch to a login page.
      if (!document.querySelector('link[rel="manifest"]')) {
        const link = document.createElement('link');
        link.rel = 'manifest';
        link.href = './manifest.json';
        link.crossOrigin = 'use-credentials';
        document.head.appendChild(link);
      }

      // Load custom themes from server (non-blocking)
      loadCustomThemesFromServer();

      // Initialize keybindings from config
      initKeybindings(config.keybindings);

      // Fetch version info (non-blocking)
      fetchSystemInfo().then(info => appVersion = info.version).catch(() => {});

      // Check if we should return to a specific section (e.g. after auth method change reload)
      const returnTo = sessionStorage.getItem('muximux_return_to');
      if (returnTo) {
        sessionStorage.removeItem('muximux_return_to');
        settingsInitialTab = returnTo as typeof settingsInitialTab;
        openSettings(false);
      }

      showDefaultApp();
      startServices();

      // Show toast notifications on WebSocket disconnect/reconnect
      let wasConnected = false;
      unsubWs = connectionState.subscribe((state) => {
        if (state === 'connected') {
          if (wasConnected) {
            toasts.success(m.toast_connectionRestored());
          }
          wasConnected = true;
        } else if (state === 'disconnected' && wasConnected) {
          toasts.warning(m.toast_connectionLost());
        }
      });

      registerLiveSync();

      loading = false;
    } catch (e) {
      // If we get a 401, auth is required
      if (e instanceof Error && e.message.includes('401')) {
        authRequired = true;
        loading = false;
      } else {
        error = e instanceof Error ? e.message : m.error_failedLoadConfig();
        loading = false;
      }
    }
  });

  onDestroy(() => {
    unsubWs?.();
    stopHealthPolling();
    disconnectWs();
    removeFramePaneTracker?.();
    bridgeCleanup?.();
  });

  async function handleLoginSuccess() {
    markSessionOk();
    // A password sign-in keeps the hash in the address, so a route saved
    // when the session ended is not needed; a later reload must not
    // bring it back.
    clearResumeHash();
    // Fix URL — the backend redirects unauthenticated requests to /login,
    // but the SPA handles auth client-side so we restore the root path.
    if (location.pathname.endsWith('/login')) {
      const base = location.pathname.replace(/\/login$/, '') || '/';
      history.replaceState(NAV_STATE, '', base + location.hash);
    }

    // Re-fetch config after login
    try {
      config = await fetchConfig();
      apps = config.apps;

      // Sync theme from server config
      if (config.theme) {
        syncFromConfig(config.theme);
      }

      // Apply the server locale (reloads the page when it differs)
      if (applyConfigLocale(config.language)) return;

      // Load custom themes from server
      loadCustomThemesFromServer();

      // Initialize keybindings from config
      initKeybindings(config.keybindings);

      // Refresh version info
      fetchSystemInfo().then(info => appVersion = info.version).catch(() => {});

      // Check if we should return to a specific section (e.g. after auth method change)
      const returnTo = sessionStorage.getItem('muximux_return_to');
      if (returnTo) {
        sessionStorage.removeItem('muximux_return_to');
        settingsInitialTab = returnTo as typeof settingsInitialTab;
        openSettings(false);
      }

      showDefaultApp();
      startServices();
      registerLiveSync();
    } catch (e) {
      error = e instanceof Error ? e.message : m.error_failedLoadConfig();
    }
  }

  // The session ended under the open dashboard (#554): drop every app frame
  // and show the sign-in screen in this top-level window. The app route
  // stays in the address (and was saved for an SSO round trip), so the
  // user lands back on it.
  function handleSessionEnded() {
    stopHealthPolling();
    disconnectWs();
    authRequired = true;
    config = null;
    apps = [];
    resetSplit();
    visitedAppNames.clear();
    visitedOrder = [];
    showSplash = true;
    showSettings = false;
    showLogs = false;
    // Nothing from the ended session may outlive it: an open confirm
    // dialog would fire an action without a session, and open overlays
    // would come back after the next sign-in.
    pendingConfirm = null;
    showCommandPalette = false;
    showShortcuts = false;
    deepLinks = {};
    prefsDeferred = false;
    authState.update((s) => ({ ...s, authenticated: false, user: null, revalidate: false }));
    toasts.info(m.toast_sessionEnded());
  }

  async function handleLogout() {
    // logout() is already called by Navigation before this fires,
    // so just clean up services and reset client state.
    stopHealthPolling();
    disconnectWs();
    authRequired = true;
    config = null;
    apps = [];
    resetSplit();
    visitedAppNames.clear();
    visitedOrder = [];
    showSplash = true;
    showSettings = false;
    prefsDeferred = false;
  }

  async function handleOnboardingComplete(detail: {
    apps: App[];
    navigation: NavigationConfig;
    groups: Group[];
    theme: ThemeConfig;
    language: string;
    setup?: import('./lib/types').SetupRequest;
    setupToken?: string;
    docker?: { enabled: boolean; endpoint: string; network_strategy: 'container_ip' | 'container_dns' | 'host_port' | 'host_docker_internal' };
  }) {
    const { apps: newApps, navigation, groups, theme, language, setup, setupToken, docker } = detail;

    try {
      // Submit security setup first (if this was initial setup). Skipped on
      // a retry once it went through, so a failed config save below does
      // not leave the wizard stuck on 409.
      if (setup && !setupSubmitted) {
        try {
          const resp = await submitSetup(setup, setupToken);
          if (!resp.success) {
            toasts.error(resp.error || m.toast_securitySetupFailed());
            return;
          }
        } catch (e) {
          if (!(e instanceof ApiError && e.status === 409)) throw e;
          // Someone else finished setup. If that enabled auth, this browser
          // has no session: close the wizard and let Login take over.
          await checkAuthStatus();
          if (!get(isAuthenticated)) {
            showOnboarding = false;
            authRequired = true;
            toasts.info(m.toast_setupCompletedElsewhere());
            return;
          }
        }
        setupSubmitted = true;
      }
      if (setupSubmitted) {
        // Re-check auth status and load config now that guard is down
        await checkAuthStatus();
        config = await fetchConfig();
        apps = config.apps;
        authRequired = config.auth?.method !== 'none' && config.auth?.method !== undefined;
      }

      if (!config) return;

      // Merge the onboarding picks onto the loaded config: groups, apps,
      // navigation and every other section already stored are kept.
      const base = config;
      const newConfig = mergeOnboardingResult(base, { apps: newApps, groups, navigation, theme, language });
      const saved = await saveConfig(newConfig, base);

      // Persist Docker discovery config if the operator opted in
      // during the wizard. The PUT merges onto the stored block, so only
      // the fields the wizard sets are sent. Best-effort: a failure here
      // doesn't roll back the rest of onboarding, since the operator can
      // always re-enable from Settings -> Discovery later.
      if (docker?.enabled) {
        try {
          const { updateDiscoveryDockerConfig } = await import('./lib/api');
          await updateDiscoveryDockerConfig({
            enabled: true,
            endpoint: docker.endpoint,
            network_strategy: docker.network_strategy,
          });
        } catch (e) {
          console.error('Failed to enable Docker discovery during onboarding:', e);
          toasts.warning(m.toast_dockerDiscoverySetupFailed());
        }
      }

      // Hide onboarding, then apply the saved config the same way a
      // Settings save does (theme, keybindings, health, locale).
      showOnboarding = false;
      if (applyConfigToShell(saved, shellState(), shellActions, shellDeps)) return;

      // After onboarding, always show the overview (splash) page
      showSplash = true;
      resetSplit();

      startServices();
      registerLiveSync();

      toasts.success(m.toast_dashboardSetupComplete());
    } catch (e) {
      console.error('Failed to save onboarding config:', e);
      toasts.error(m.toast_failedSaveConfig());
    }
  }

  function safeHostOf(rawUrl: string): string {
    try {
      return new URL(rawUrl).host;
    } catch {
      return rawUrl;
    }
  }

  async function fireAction(app: App) {
    if (firingApps.has(app.name)) return;
    firingApps.add(app.name);
    const showToast = app.http_action_show_toast ?? true;
    try {
      const r = await fireAppAction(app.name);
      if (!showToast) return;
      const method = r.method ?? app.http_action_method ?? 'POST';
      const host = r.url_host ?? safeHostOf(app.url);
      if (r.error) {
        toasts.error(`${method} ${host} -> ${r.error}`);
      } else if (r.status !== undefined && r.status >= 200 && r.status < 300) {
        toasts.success(`${method} ${host} -> ${r.status} (${r.latency_ms}ms)`);
      } else {
        toasts.error(`${method} ${host} -> ${r.status} (${r.latency_ms}ms)`);
      }
    } catch (e) {
      if (showToast) {
        const msg = e instanceof Error ? e.message : String(e);
        toasts.error(`${app.name}: ${msg}`);
      }
    } finally {
      firingApps.delete(app.name);
    }
  }

  function selectApp(app: App, e?: MouseEvent, preserveOverview = true) {
    // Middle-click on an action app must stay a no-op (as it was before
    // auxclick handling existed) -- falling through would fire the webhook.
    if (e?.button === 1 && app.open_mode === 'http_action') return;
    const url = getEffectiveUrl(app);
    // Ctrl/Cmd+Click or middle-click opens a new browser tab regardless of
    // the app's open_mode (#407); http_action is excluded inside wantsNewTab.
    // No trackVisit here: the LRU iframe cache is for in-dashboard views,
    // and marking the app visited would mount a hidden iframe for it (and
    // could evict a live one when max_open_tabs is set).
    if (wantsNewTab(e, app)) {
      window.open(url, '_blank');
      return;
    }
    if (app.open_mode === 'new_tab') {
      window.open(url, '_blank');
    } else if (app.open_mode === 'new_window') {
      window.open(url, app.name);
    } else if (app.open_mode === 'redirect') {
      // Bug fix: previously fell through to iframe behaviour because
      // there was no explicit branch for `redirect`. The badge said
      // redirect but the panel rendered an iframe.
      window.location.href = url;
    } else if (app.open_mode === 'http_action') {
      if (firingApps.has(app.name)) return;
      if (app.http_action_confirm) {
        pendingConfirm = app;
        return;
      }
      void fireAction(app);
    } else {
      // Open the app only once the session is known to be good (#554).
      runWithSession(() => {
        trackVisit(app.name);
        setPanelApp(app);
        showSplash = false;
        showLogs = false;
        updateHash(preserveOverview);
      });
    }
  }

  // Track the current hash so we can distinguish "navigate to a different view"
  // (pushState -- creates a back-button entry) from "update the same view"
  // (replaceState -- no new entry).
  let currentNavHash = '';
  // Set while a Settings close is followed by its own navigation.
  let settingsCloseKeepsEntry = false;
  // Set from the history.back() that closes Settings or Logs until its popstate.
  let overlaySteppingBack = false;
  // Whether the overview was showing when Logs opened over it.
  let splashUnderLogs = false;
  // The hashchange of that same traversal needs no handling.
  let skipNextHashChange = false;

  // Whether an app frame is the one shown, with nothing covering it.
  function frameVisible(frame: HTMLIFrameElement): boolean {
    return isFrameVisible(frame, {
      splash: showSplash,
      logs: showLogs,
      settings: showSettings,
      commandPalette: showCommandPalette,
      shortcuts: showShortcuts,
    });
  }

  function baseUrl(): string {
    return (globalThis as unknown as Record<string, string>).__MUXIMUX_BASE__ || '';
  }

  // An accepted request from an embedded app (navigationBridge.ts).
  function navigateFromApp(req: Parameters<typeof applyNavigate>[0]) {
    runWithSession(() => {
      applyNavigate(req, deepLinks, trackVisit);
      showSplash = false;
      showLogs = false;
      updateHash();
    });
  }

  function navigateHash(newHash: string, preserveOverview = false, pushedState: object = NAV_STATE) {
    if (newHash !== currentNavHash && (currentNavHash !== '' || preserveOverview)) {
      history.pushState(pushedState, '', newHash);
    } else {
      history.replaceState(NAV_STATE, '', newHash);
    }
    currentNavHash = newHash;
  }

  function updateHash(preserveOverview = false) {
    const newHash = layoutHash();
    if (newHash) navigateHash(newHash, preserveOverview);
  }

  function clearHash() {
    if (location.hash) {
      const target = location.pathname + location.search;
      if (currentNavHash) {
        history.pushState(NAV_STATE, '', target);
      } else {
        history.replaceState(NAV_STATE, '', target);
      }
      currentNavHash = '';
    }
  }

  /**
   * Closes Settings through its unsaved-changes prompt. Returns false while
   * the prompt is showing (or a save is in flight) and Settings stays open.
   * Settings calls onclose, which flips showSettings and fixes the hash.
   */
  function closeSettings(): boolean {
    if (!showSettings) return true;
    // Still loading: nothing to lose yet.
    if (!settingsRef?.requestClose) { handleSettingsClosed(); return true; }
    return settingsRef.requestClose() !== false;
  }

  function handleSettingsClosed() {
    showSettings = false;
    // Closed without saving after a push: apply what the dialog held back.
    // (A save clears the flag; its apply step already covered these.)
    if (prefsDeferred) {
      prefsDeferred = false;
      if (config) reapplyDeferredPrefs(config, shellDeps);
    }
    settingsInitialTab = 'general';
    settingsEditAppName = null;
    if (location.hash !== '#settings') return;
    if (settingsCloseKeepsEntry || !isOverlayEntry(history.state)) {
      if (splitState.panels[0]) updateHash(); else clearHash();
      return;
    }
    // Settings sits on an entry Muximux pushed over the view below: step
    // back to that entry, so Back does not reopen Settings. The popstate
    // handler then lines the entry's URL up with the view.
    overlaySteppingBack = true;
    history.back();
  }

  // Logs covers the view it was opened from. Closing it returns to that
  // view (the open app, else the overview), the same way as Settings.
  function closeLogs() {
    showLogs = false;
    // Back to what Logs covered: the overview, or the app view when a pane
    // (either one) still holds an app.
    showSplash = splashUnderLogs || !(splitState.panels[0] || splitState.panels[1]);
    if (location.hash === '#logs' && isOverlayEntry(history.state)) {
      overlaySteppingBack = true;
      history.back();
    } else if (showSettings) {
      // Settings is still open on top; its entry stays the current one.
    } else if (showSplash) {
      clearHash();
    } else {
      updateHash();
    }
  }

  // Shows Logs over the current view and remembers whether that view was
  // the overview, so closeLogs can return to it.
  function showLogsView() {
    if (!showLogs) splashUnderLogs = showSplash;
    showLogs = true;
    showSplash = false;
  }

  // The URL of the view now on top: Settings and Logs have their own, an
  // app view has its layout hash, and the overview has none.
  function syncEntryToView() {
    let viewHash = showSplash ? '' : layoutHash();
    if (showLogs) viewHash = '#logs';
    if (showSettings) viewHash = '#settings';
    if (location.hash !== viewHash) {
      history.replaceState(NAV_STATE, '', viewHash || location.pathname + location.search);
    }
    currentNavHash = viewHash;
  }

  function navigateHome() {
    // Going home adds its own entry; Settings must not step back first.
    settingsCloseKeepsEntry = true;
    const closed = closeSettings();
    settingsCloseKeepsEntry = false;
    if (!closed) return;
    showSplash = true;
    showLogs = false;
    resetSplit();
    clearHash();
  }

  // preserveOverview: opened by the user, so the overview keeps its own
  // history entry and Back returns to it. The reopen after a reload passes
  // false and reuses the current entry.
  async function openSettings(preserveOverview = true) {
    await loadSettings();
    showSettings = true;
    navigateHash('#settings', preserveOverview, OVERLAY_STATE);
  }

  async function openLogs() {
    await loadLogs();
    showLogsView();
    navigateHash('#logs', true, OVERLAY_STATE);
  }

  /** Try to select the app whose slug matches the URL hash (e.g. /#plex, /#my-cool-app, /#plex+sonarr).
   *  Also handles reserved hashes: #settings, #logs, #overview. */
  // entryState is history.state of the entry hashchange landed on; the
  // default (a Muximux entry) means "not a link click".
  function selectAppFromHash(entryState: unknown = NAV_STATE): boolean {
    const { route: hash, paths } = parseHashRoute(location.hash.slice(1));
    if (!hash || !apps.length) return false;
    // Deep-link paths (#emby?path=...) are applied once and not kept: the
    // entry is rewritten to the plain route, so reload and Back/Forward see
    // the usual #emby. The entry's state is kept (a link click stays a link
    // click for applyLinkHash).
    if (location.hash !== '#' + hash) {
      history.replaceState(history.state, '', location.pathname + location.search + '#' + hash);
      if (currentNavHash) currentNavHash = '#' + hash;
    }
    const selected = selectRoute(hash, entryState);
    if (selected && paths.size) applyHashPaths(paths, apps, deepLinks, baseUrl());
    return selected;
  }

  function selectRoute(hash: string, entryState: unknown): boolean {

    // Reserved hashes
    if (hash === 'settings') {
      if (get(isAdmin)) loadSettings().then(() => showSettings = true);
      return true;
    }
    if (hash === 'logs') {
      loadLogs().then(showLogsView);
      return true;
    }
    if (hash === 'overview') {
      showSplash = true;
      showLogs = false;
      clearHash();
      return true;
    }

    if (hash.includes('+')) {
      const [slug1, slug2] = hash.split('+', 2);
      const app1 = apps.find(a => slugify(a.name) === slug1);
      const app2 = apps.find(a => slugify(a.name) === slug2);
      if (app1 && app2 && !isMobile) {
        trackVisit(app1.name);
        trackVisit(app2.name);
        if (!splitState.enabled) enableSplit('horizontal');
        splitState.activePanel = 0;
        setPanelApp(app1);
        splitState.activePanel = 1;
        setPanelApp(app2);
        showSplash = false;
        showLogs = false;
        return true;
      }
      if (app1) {
        trackVisit(app1.name);
        setPanelApp(app1);
        showSplash = false;
        showLogs = false;
        updateHash();
        return true;
      }
    }

    const app = apps.find(a => slugify(a.name) === hash);
    if (app) {
      // A link click while split keeps the other pane (linkNavigation.ts).
      const linkHash = applyLinkHash(app, { entryState, isMobile, trackVisit });
      if (linkHash !== null) {
        showSplash = false;
        showLogs = false;
        currentNavHash = linkHash;
        return true;
      }
      // The browser already created the entry for this hash.
      selectApp(app, undefined, false);
      return true;
    }
    return false;
  }

  // base is the config the Settings dialog loaded; the server merges the
  // save three-way against it. Rethrows on failure so Settings stays open
  // with the user's edits.
  async function handleSaveConfig(newConfig: Config, base?: Config): Promise<void> {
    try {
      const saved = await saveConfig(newConfig, base);
      // Settings closes right after a successful save, so it counts as
      // closed here (the splash behaves as before). The locale reload, if
      // any, runs last inside the apply step.
      applyConfigToShell(saved, { ...shellState(), showSettings: false }, shellActions, shellDeps);
      prefsDeferred = false;
      toasts.success(m.toast_settingsSaved());
    } catch (e) {
      console.error('Failed to save config:', e);
      toasts.error(m.toast_failedSaveConfig());
      throw e;
    }
  }

  function refreshActiveApp() {
    if (!currentApp || showSplash) return;
    const frame = document.querySelector<HTMLIFrameElement>(`iframe[data-app="${currentApp.name}"]`);
    if (frame) frame.src = frame.src;
  }

  // Handle command palette actions
  function handleCommandAction(actionId: string) {
    showCommandPalette = false;

    switch (actionId) {
      case 'settings':
        if (get(isAdmin)) openSettings();
        break;
      case 'shortcuts':
        loadShortcutsHelp().then(() => showShortcuts = true);
        break;
      case 'fullscreen':
        toggleFullscreen();
        break;
      case 'refresh':
        refreshActiveApp();
        break;
      case 'home':
        navigateHome();
        break;
      case 'logout':
        handleLogout();
        break;
      case 'logs':
        openLogs();
        break;
      case 'theme-dark':
        setTheme('dark');
        toasts.success(m.toast_switchedToDark());
        break;
      case 'theme-light':
        setTheme('light');
        toasts.success(m.toast_switchedToLight());
        break;
      case 'theme-system':
        setTheme('system');
        toasts.success(m.toast_usingSystemTheme());
        break;
    }
  }

  function handleKeydown(event: KeyboardEvent) {
    // Don't trigger shortcuts when not authenticated or on login page
    if (authRequired && !$isAuthenticated) {
      return;
    }

    // Don't trigger shortcuts when typing in inputs or custom dropdowns (except Escape)
    const target = event.target as HTMLElement;
    if (target instanceof HTMLInputElement || target instanceof HTMLTextAreaElement || target.role === 'combobox') {
      if (event.key === 'Escape') {
        if (showCommandPalette) showCommandPalette = false;
        else if (showSettings) {
          if (!settingsRef?.handleEscape()) closeSettings();
        }
      }
      return;
    }

    // Escape is always hardcoded for closing modals
    if (event.key === 'Escape') {
      if (showCommandPalette) showCommandPalette = false;
      else if (showSettings) {
        // Let Settings close its sub-modals first; only close Settings itself if no sub-modal was open
        if (!settingsRef?.handleEscape()) closeSettings();
      }
      else if (showShortcuts) showShortcuts = false;
      else if (showLogs) { closeLogs(); }
      else if (!showSplash && currentApp) showSplash = true;
      return;
    }

    // Find the action for this key event using customizable keybindings
    const action = findAction(event);
    if (!action) return;

    // Prevent default for most actions
    event.preventDefault();

    // Execute the action
    executeAction(action);
  }

  function executeAction(action: KeyAction) {
    debug('keys', 'action', action);
    switch (action) {
      case 'search':
        loadCommandPalette().then(() => showCommandPalette = true);
        break;
      case 'settings':
        if ($isAdmin) { if (showSettings) closeSettings(); else openSettings(); }
        break;
      case 'shortcuts':
        if (showShortcuts) { showShortcuts = false; } else { loadShortcutsHelp().then(() => showShortcuts = true); }
        break;
      case 'home':
        navigateHome();
        break;
      case 'logs':
        if (showLogs) { closeLogs(); } else openLogs();
        break;
      case 'refresh':
        refreshActiveApp();
        break;
      case 'fullscreen':
        toggleFullscreen();
        break;
      case 'nextApp':
        if (apps.length > 0) {
          const currentIndex = currentApp ? apps.findIndex(a => a.name === currentApp?.name) : -1;
          const nextIndex = (currentIndex + 1) % apps.length;
          selectApp(apps[nextIndex]);
        }
        break;
      case 'prevApp':
        if (apps.length > 0) {
          const currentIndex = currentApp ? apps.findIndex(a => a.name === currentApp?.name) : -1;
          const prevIndex = (currentIndex - 1 + apps.length) % apps.length;
          selectApp(apps[prevIndex]);
        }
        break;
      case 'app1':
      case 'app2':
      case 'app3':
      case 'app4':
      case 'app5':
      case 'app6':
      case 'app7':
      case 'app8':
      case 'app9': {
        const slot = parseInt(action.replace('app', ''));
        const shortcutApp = apps.find(a => a.shortcut === slot);
        if (shortcutApp) {
          selectApp(shortcutApp);
        }
        break;
      }
    }
  }
</script>

<!-- Dynamic page title -->
<svelte:head>
  <title>{tabTitle}</title>
</svelte:head>

<svelte:window onkeydown={handleKeydown} />

{#if loading || !authChecked}
  <div class="flex items-center justify-center h-full" style="background: var(--bg-base);">
    <div class="text-center">
      <div class="animate-spin rounded-full h-12 w-12 border-b-2 mx-auto" style="border-color: var(--accent-primary);"></div>
      <p class="mt-4" style="color: var(--text-muted);">{m.common_loadingApp()}</p>
    </div>
  </div>
{:else if ($setupRequired || showOnboarding) && OnboardingWizardComponent}
  <OnboardingWizardComponent
    needsSetup={$setupRequired || showOnboarding}
    oncomplete={handleOnboardingComplete}
  />
{:else if authRequired && !$isAuthenticated}
  <Login onsuccess={handleLoginSuccess} />
{:else if error}
  <div class="flex items-center justify-center h-full" style="background: var(--bg-base);">
    <ErrorState
      title={m.error_failedLoadDashboard()}
      message={error}
      icon="network"
      onretry={() => window.location.reload()}
    />
  </div>
{:else if config}
  <!-- Main layout container - direction changes based on nav position -->
  <div
    class="h-full overflow-hidden"
    style="background: var(--bg-base);"
    class:flex={!$isFullscreen}
    class:flex-row={isHorizontalLayout && navPosition === 'left' && !$isFullscreen}
    class:flex-row-reverse={isHorizontalLayout && navPosition === 'right' && !$isFullscreen}
    class:flex-col={!isHorizontalLayout && navPosition === 'top' && !$isFullscreen}
    class:flex-col-reverse={!isHorizontalLayout && navPosition === 'bottom' && !$isFullscreen}
  >
    <!-- Navigation (hidden in fullscreen mode) -->
    {#if !$isFullscreen}
      <Navigation
        {apps}
        {currentApp}
        {config}
        {showSplash}
        onselect={(app, e) => selectApp(app, e)}
        oneditapp={(app) => { settingsInitialTab = 'apps'; settingsEditAppName = app.name; openSettings(); }}
        onsearch={() => { loadCommandPalette().then(() => showCommandPalette = true); }}
        onsplash={() => { if (showSplash && splitState.panels[0]) { showSplash = false; } else { navigateHome(); } }}
        onsettings={() => { if (showSettings) closeSettings(); else openSettings(); }}
        onlogs={() => { if (showLogs) { closeLogs(); } else openLogs(); }}
        onlogout={handleLogout}
        splitEnabled={splitState.enabled}
        splitOrientation={splitState.orientation}
        splitActivePanel={splitState.activePanel}
        onsplithorizontal={() => { showSplash = false; showLogs = false; enableSplit('horizontal'); updateHash(); }}
        onsplitvertical={() => { showSplash = false; showLogs = false; enableSplit('vertical'); updateHash(); }}
        onsplitclose={() => { disableSplit(); updateHash(); showSplash = !splitState.panels[0]; }}
        onsplitpanel={(panel) => setActivePanel(panel)}
        onrefresh={refreshActiveApp}
      />
    {/if}

    <!-- Main content area - with swipe gesture support on mobile -->
    <main
      class="flex-1 overflow-hidden relative"
      bind:this={mainContentElement}
      onpointerdown={isMobile ? swipeHandlers.onpointerdown : undefined}
      onpointermove={isMobile ? swipeHandlers.onpointermove : undefined}
      onpointerup={isMobile ? swipeHandlers.onpointerup : undefined}
      onpointercancel={isMobile ? swipeHandlers.onpointercancel : undefined}
    >
      {#if showSplash && !$isFullscreen}
        <Splash {apps} {config} onselect={(app, e) => selectApp(app, e)} onsettings={$isAdmin ? () => openSettings() : undefined} onabout={() => { settingsInitialTab = 'about'; openSettings(); }} />
      {:else if showLogs && LogsComponent}
        <LogsComponent onclose={closeLogs} />
      {:else if $isFullscreen && !currentApp}
        <Splash {apps} {config} onselect={(app, e) => selectApp(app, e)} onsettings={$isAdmin ? () => openSettings() : undefined} onabout={() => { settingsInitialTab = 'about'; openSettings(); }} />
      {/if}

      {#if splitState.enabled}
        <!-- Split view: two panel slots with divider -->
        <div
          class="absolute inset-0 flex"
          class:flex-row={splitState.orientation === 'horizontal'}
          class:flex-col={splitState.orientation === 'vertical'}
          style:visibility={showSplash || showLogs ? 'hidden' : 'visible'}
        >
          <!-- Panel 0 -->
          <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_noninteractive_element_interactions -->
          <div
            class="relative overflow-hidden"
            style:flex="{splitState.dividerPosition} 1 0%"
            data-pane="0"
            onclick={() => setActivePanel(0)}
            role="region"
            aria-label="Split panel 1"
          >
            {#each visitedApps as app (app.name)}
              <div
                class="absolute inset-0"
                style:visibility={splitState.panels[0]?.name === app.name ? 'visible' : 'hidden'}
              >
                <AppFrame {app} deepLink={deepLinks[deepLinkKey(0, app.name)]} ondeeplinkused={(seq) => consumeDeepLink(deepLinks, deepLinkKey(0, app.name), seq)} />
              </div>
            {/each}
            {#if !splitState.panels[0]}
              <div class="absolute inset-0 flex flex-col items-center justify-center gap-3" style="background: var(--bg-primary);">
                <svg class="w-10 h-10" style="color: var(--text-muted); opacity: 0.4;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="1.5">
                  <path stroke-linecap="round" stroke-linejoin="round" d="M13.5 6H5.25A2.25 2.25 0 003 8.25v10.5A2.25 2.25 0 005.25 21h10.5A2.25 2.25 0 0018 18.75V10.5m-4.5-4.5L21 3m0 0h-5.25M21 3v5.25" />
                </svg>
                <p class="text-sm" style="color: var(--text-muted);">{m.common_selectApp()}</p>
              </div>
            {/if}
          </div>

          <SplitDivider
            orientation={splitState.orientation}
            activePanel={splitState.activePanel}
            onresize={(pos) => updateDividerPosition(pos)}
            ondblclick={() => updateDividerPosition(0.5)}
          />

          <!-- Panel 1 -->
          <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_noninteractive_element_interactions -->
          <div
            class="relative overflow-hidden"
            style:flex="{1 - splitState.dividerPosition} 1 0%"
            data-pane="1"
            onclick={() => setActivePanel(1)}
            role="region"
            aria-label="Split panel 2"
          >
            {#each visitedApps as app (app.name)}
              <div
                class="absolute inset-0"
                style:visibility={splitState.panels[1]?.name === app.name ? 'visible' : 'hidden'}
              >
                <AppFrame {app} deepLink={deepLinks[deepLinkKey(1, app.name)]} ondeeplinkused={(seq) => consumeDeepLink(deepLinks, deepLinkKey(1, app.name), seq)} />
              </div>
            {/each}
            {#if !splitState.panels[1]}
              <div class="absolute inset-0 flex flex-col items-center justify-center gap-3" style="background: var(--bg-primary);">
                <svg class="w-10 h-10" style="color: var(--text-muted); opacity: 0.4;" fill="none" viewBox="0 0 24 24" stroke="currentColor" stroke-width="1.5">
                  <path stroke-linecap="round" stroke-linejoin="round" d="M13.5 6H5.25A2.25 2.25 0 003 8.25v10.5A2.25 2.25 0 005.25 21h10.5A2.25 2.25 0 0018 18.75V10.5m-4.5-4.5L21 3m0 0h-5.25M21 3v5.25" />
                </svg>
                <p class="text-sm" style="color: var(--text-muted);">{m.common_selectApp()}</p>
              </div>
            {/if}
          </div>
        </div>
      {:else}
        <!-- Single view (original behavior) -->
        {#each visitedApps as app (app.name)}
          <div
            class="absolute inset-0"
            style:visibility={!showSplash && !showLogs && splitState.panels[0]?.name === app.name ? 'visible' : 'hidden'}
          >
            <AppFrame {app} deepLink={deepLinks[deepLinkKey(0, app.name)]} ondeeplinkused={(seq) => consumeDeepLink(deepLinks, deepLinkKey(0, app.name), seq)} />
          </div>
        {/each}
      {/if}
    </main>

    <!-- Fullscreen exit button -->
    {#if $isFullscreen}
      <div class="fixed top-4 end-4 z-50 flex items-center gap-2">
        <button
          aria-label={m.nav_exitFullscreen()}
          class="fullscreen-exit-btn p-2 rounded-lg backdrop-blur-sm shadow-lg transition-all opacity-30 hover:opacity-100"
          onclick={exitFullscreen}
          title={m.nav_exitFullscreen()}
        >
          <svg class="w-5 h-5" fill="none" viewBox="0 0 24 24" stroke="currentColor">
            <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M6 18L18 6M6 6l12 12" />
          </svg>
        </button>
      </div>
    {/if}
  </div>

  <!-- Settings panel -->
  {#if showSettings && SettingsComponent}
    <SettingsComponent
      bind:this={settingsRef}
      {config}
      {apps}
      initialTab={settingsInitialTab}
      initialEditAppName={settingsEditAppName}
      onclose={handleSettingsClosed}
      onsave={(c: Config, b: Config) => handleSaveConfig(c, b)}
      onauthchange={(auth: Config['auth']) => { if (config) config.auth = auth; }}
    />
  {/if}

  <!-- Keyboard shortcuts help -->
  {#if showShortcuts && ShortcutsHelpComponent}
    <ShortcutsHelpComponent onclose={() => showShortcuts = false} />
  {/if}

  <!-- Command palette -->
  {#if showCommandPalette && CommandPaletteComponent}
    <CommandPaletteComponent
      {apps}
      onselect={(app: App) => { selectApp(app); showCommandPalette = false; }}
      onaction={(actionId: string) => handleCommandAction(actionId)}
      onclose={() => showCommandPalette = false}
    />
  {/if}
{/if}

{#if pendingConfirm}
  {#await import('./components/ConfirmActionModal.svelte') then ConfirmActionModalModule}
    <ConfirmActionModalModule.default
      app={pendingConfirm}
      onConfirm={() => {
        const a = pendingConfirm!;
        pendingConfirm = null;
        void fireAction(a);
      }}
      onCancel={() => { pendingConfirm = null; }}
    />
  {/await}
{/if}

<!-- Toast notifications (always rendered, position adapts to nav) -->
<Toaster position={toastPosition} theme={$isDarkTheme ? 'dark' : 'light'} richColors />

<!-- Visually-hidden live region for screen-reader announcements (e.g. keyboard reordering) -->
<Announcer />

<style>
  .fullscreen-exit-btn {
    background: var(--glass-bg);
    color: var(--text-primary);
    border: 1px solid var(--border-default);
  }

  .fullscreen-exit-btn:hover {
    background: var(--bg-hover);
  }
</style>
