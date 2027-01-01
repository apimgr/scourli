const FETCH_TIMEOUT_MS = 30000;
const BOOT_RECOVERY_TIMEOUT_MS = 10000;
const nativeFetch = window.fetch.bind(window);
const buildStamp = document.documentElement.dataset.build || '';
const recoveredKey = 'search_recovered';
let activeRegistration;

function applicationBasePath() {
  return (document.documentElement.dataset.basePath || '').replace(/\/+$/u, '');
}

function hasDirtyForm() {
  return Array.from(document.forms).some((form) => form.dataset.dirty === 'true');
}

document.addEventListener('input', (event) => {
  if (event.target.form) event.target.form.dataset.dirty = 'true';
});
document.addEventListener('change', (event) => {
  if (event.target.form) event.target.form.dataset.dirty = 'true';
});

function recoverForNewBuild() {
  if (sessionStorage.getItem(recoveredKey)) return;
  sessionStorage.setItem(recoveredKey, 'true');
  window.location.reload();
}

async function fetchWithTimeout(input, init = {}) {
  const controller = new AbortController();
  const abortFromCaller = () => controller.abort();
  init.signal?.addEventListener('abort', abortFromCaller, { once: true });
  const timeout = window.setTimeout(() => controller.abort(), FETCH_TIMEOUT_MS);
  try {
    const response = await nativeFetch(input, { ...init, signal: controller.signal });
    const responseBuild = response.headers.get('X-Build');
    if (responseBuild && buildStamp && responseBuild !== buildStamp) {
      if (!hasDirtyForm()) recoverForNewBuild();
      else showToast(document.documentElement.dataset.updateAvailable, 'info');
    }
    if (response.status === 503) {
      const delay = Number(response.headers.get('Retry-After'));
      if (Number.isFinite(delay) && delay > 0 && delay < FETCH_TIMEOUT_MS / 1000) {
        await new Promise((resolve) => window.setTimeout(resolve, delay * 1000));
        return nativeFetch(input, { ...init, signal: controller.signal });
      }
    }
    return response;
  } finally {
    window.clearTimeout(timeout);
    init.signal?.removeEventListener('abort', abortFromCaller);
  }
}

function renderBootFailure() {
  const dock = document.getElementById('banner-dock');
  const template = document.getElementById('reconnecting-banner-template');
  if (!dock || !template || dock.querySelector('[data-reconnecting-banner]')) return;
  const banner = template.content.firstElementChild.cloneNode(true);
  banner.dataset.reconnectingBanner = 'true';
  dock.appendChild(banner);
  if (window.caches) window.caches.keys().catch(() => {});

  const registrations = navigator.serviceWorker?.getRegistrations();
  registrations?.then((items) => {
    const rootScope = new URL('/', window.location.origin).href;
    items.find((registration) => registration.scope === rootScope)?.update().catch(() => {});
  }).catch(() => {});

  const apiBase = document.documentElement.dataset.apiBase || '';
  const healthURL = `${apiBase}/server/healthz`;
  var retryDelay = 1000;
  const refresh = async () => {
    try {
      const response = await fetchWithTimeout(healthURL, { credentials: 'same-origin' });
      if (response.ok) {
        sessionStorage.removeItem(recoveredKey);
        window.location.reload();
        return;
      }
    } catch {}
    retryDelay = Math.min(30000, retryDelay * 2);
    const jitteredDelay = Math.round(retryDelay * (0.8 + Math.random() * 0.4));
    window.setTimeout(refresh, jitteredDelay);
  };
  window.setTimeout(refresh, retryDelay);
}

function setupBootRecovery() {
  const apiBase = document.documentElement.dataset.apiBase || '';
  if (!apiBase) return;
  const controller = new AbortController();
  const timeout = window.setTimeout(() => controller.abort(), BOOT_RECOVERY_TIMEOUT_MS);
  fetchWithTimeout(`${apiBase}/server/healthz`, { credentials: 'same-origin', signal: controller.signal })
    .then((response) => {
      if (!response.ok) renderBootFailure();
      if (response.headers.get('X-Build') === buildStamp) sessionStorage.removeItem(recoveredKey);
    })
    .catch(renderBootFailure)
    .finally(() => window.clearTimeout(timeout));
}

const copyButtons = document.querySelectorAll('[data-js-copy]');

function copyValue(button) {
  const targetID = button.dataset.copyTarget;
  const target = targetID ? document.getElementById(targetID) : button.closest('.code-block')?.querySelector('.copy-value');
  const value = button.dataset.copy || (target ? target.textContent.trim() : '');
  if (!value || !navigator.clipboard || !navigator.clipboard.writeText) return;

  navigator.clipboard.writeText(value).then(() => {
    const feedback = button.querySelector('.copy-text');
    const originalFeedback = feedback?.textContent;
    button.setAttribute('aria-label', button.dataset.copiedLabel || button.textContent.trim());
    if (feedback) feedback.textContent = button.dataset.copiedLabel || originalFeedback;
    button.classList.add('is-copied');
    window.setTimeout(() => {
      button.classList.remove('is-copied');
      if (feedback) feedback.textContent = originalFeedback;
    }, 1600);
  }).catch(() => {
    button.setAttribute('aria-label', button.dataset.copyErrorLabel || button.textContent.trim());
  });
}

copyButtons.forEach((button) => button.addEventListener('click', () => copyValue(button)));

function setSubmitBusy(form, busy) {
  Array.from(form.elements).filter((control) => control.type === 'submit').forEach((control) => {
    if (busy) {
      control.dataset.idleText ??= control.tagName === 'INPUT' ? control.value : control.textContent;
      control.style.setProperty('--btn-hold-width', `${control.offsetWidth}px`);
      control.setAttribute('aria-busy', 'true');
      control.setAttribute('aria-disabled', 'true');
      if (control.dataset.loadingText) {
        if (control.tagName === 'INPUT') control.value = control.dataset.loadingText;
        else control.textContent = control.dataset.loadingText;
      }
      return;
    }
    control.removeAttribute('aria-busy');
    control.removeAttribute('aria-disabled');
    control.style.removeProperty('--btn-hold-width');
    if (control.dataset.idleText) {
      if (control.tagName === 'INPUT') control.value = control.dataset.idleText;
      else control.textContent = control.dataset.idleText;
      delete control.dataset.idleText;
    }
  });
  if (busy) form.dataset.submitting = 'true';
  else delete form.dataset.submitting;
}

document.addEventListener('submit', (event) => {
  const form = event.target;
  if (form.method === 'dialog') return;
  if (form.dataset.submitting) {
    event.preventDefault();
    event.stopImmediatePropagation();
    return;
  }
  setSubmitBusy(form, true);
}, true);

document.addEventListener('submit', (event) => {
  const form = event.target;
  if (event.defaultPrevented && !form.dataset.asyncSubmission) setSubmitBusy(form, false);
});

window.addEventListener('pageshow', (event) => {
  if (event.persisted) document.querySelectorAll('form[data-submitting]').forEach((form) => setSubmitBusy(form, false));
});

function getToastContainer() {
  return document.getElementById('toast-container');
}

function showToast(message, type = 'info') {
  const container = getToastContainer();
  const template = document.getElementById('toast-template');
  if (!container || !template || !message) return;
  const toast = template.content.firstElementChild.cloneNode(true);
  const variants = ['info', 'success', 'warning', 'error'];
  const variant = variants.includes(type) ? type : 'info';
  toast.classList.add(`toast-${variant}`);
  toast.setAttribute('role', variant === 'error' || variant === 'warning' ? 'alert' : 'status');
  toast.querySelector('[data-toast-message]').textContent = message;
  toast.querySelector('[data-toast-dismiss]').addEventListener('click', () => toast.remove());
  container.appendChild(toast);
  const duration = TOAST_DURATIONS[type] ?? TOAST_DURATIONS.info;
  if (duration > 0) window.setTimeout(() => toast.remove(), duration);
}

function configuredToastDuration(value, fallback) {
  if (value === undefined || value === '') return fallback;
  const seconds = Number(value);
  return Number.isFinite(seconds) && seconds >= 0 ? seconds * 1000 : fallback;
}

const toastContainer = getToastContainer();
const TOAST_DURATIONS = Object.freeze({
  success: configuredToastDuration(toastContainer && toastContainer.dataset.toastDuration, 3000),
  info: configuredToastDuration(toastContainer && toastContainer.dataset.toastDuration, 3000),
  warning: configuredToastDuration(toastContainer && toastContainer.dataset.toastWarningDuration, 5000),
  error: 0
});

window.showToast = showToast;

function setupDialogTriggers() {
  document.querySelectorAll('dialog.modal').forEach((dialog) => {
    dialog.addEventListener('click', (event) => {
      if (event.target === dialog && dialog.matches(':modal')) dialog.close();
    });
  });

  document.querySelectorAll('[data-js-gallery-open-dialog][aria-controls]').forEach((trigger) => {
    const dialog = document.getElementById(trigger.getAttribute('aria-controls'));
    if (!dialog || typeof dialog.showModal !== 'function') return;
    trigger.addEventListener('click', () => dialog.showModal());
  });

  document.querySelectorAll('[data-action="cookie-preferences"]').forEach((trigger) => {
    trigger.addEventListener('click', (event) => {
      const dialog = document.getElementById('cookie-preferences-modal');
      if (dialog && typeof dialog.showModal === 'function') {
        event.preventDefault();
        dialog.showModal();
      }
    });
  });
}

function enhanceServerForm(form, onSuccess, beforeSubmit) {
  form.addEventListener('submit', async (event) => {
    event.preventDefault();
    form.dataset.asyncSubmission = 'true';
    try {
      if (beforeSubmit) beforeSubmit(form);
      const response = await fetchWithTimeout(form.action, {
        method: 'POST',
        body: new FormData(form),
        credentials: 'same-origin'
      });
      if (!response.ok) throw new Error('Request failed');
      await onSuccess(response);
    } catch {
      form.submit();
    } finally {
      delete form.dataset.asyncSubmission;
      setSubmitBusy(form, false);
    }
  });
}

document.querySelectorAll('.cookie-consent-form').forEach((form) => {
  enhanceServerForm(form, () => document.getElementById('cookie-consent')?.remove());
});

document.querySelectorAll('.site-banner-dismiss').forEach((form) => {
  enhanceServerForm(form, () => form.closest('.site-banner')?.remove());
});

document.querySelectorAll('.theme-toggle-form').forEach((form) => {
  enhanceServerForm(form, async (response) => {
    if (new URL(response.url).searchParams.has('consent_required')) throw new Error('Preferences consent is required');
    const page = new DOMParser().parseFromString(await response.text(), 'text/html');
    const theme = Array.from(page.documentElement.classList).find((name) => /^theme-(dark|light|auto)$/u.test(name));
    if (theme) {
      document.documentElement.classList.remove('theme-dark', 'theme-light', 'theme-auto');
      document.documentElement.classList.add(theme);
    }
  }, (themeForm) => {
    const themes = ['dark', 'light', 'auto'];
    const current = themes.find((name) => document.documentElement.classList.contains(`theme-${name}`)) || 'dark';
    themeForm.elements.theme.value = themes[(themes.indexOf(current) + 1) % themes.length];
  });
});

let updateAccepted = false;
let reloading = false;

function isInstalledApp() {
  return window.matchMedia('(display-mode: standalone)').matches || window.navigator.standalone === true;
}

function reloadOnce() {
  if (reloading) return;
  reloading = true;
  window.location.reload();
}

function showUpdateNotification(newWorker) {
  if (!isInstalledApp()) {
    const worker = newWorker;
    worker.postMessage({ type: 'SKIP_WAITING' });
    return;
  }
  const dock = document.getElementById('banner-dock');
  const template = document.getElementById('update-banner-template');
  if (!dock || !template || dock.querySelector('[data-pwa-update-banner]')) return;
  const banner = template.content.firstElementChild.cloneNode(true);
  banner.dataset.pwaUpdateBanner = 'true';
  banner.querySelector('[data-update-now]').addEventListener('click', () => {
    updateAccepted = true;
    newWorker.postMessage({ type: 'SKIP_WAITING' });
    window.setTimeout(reloadOnce, 5000);
  });
  banner.querySelector('[data-update-later]').addEventListener('click', () => banner.remove());
  dock.appendChild(banner);
}

function showUpdateBanner(newWorker) {
  showUpdateNotification(newWorker);
}

if ('serviceWorker' in navigator) {
  navigator.serviceWorker.addEventListener('controllerchange', () => {
    if (activeRegistration) postOfflineVariant(activeRegistration);
    if (updateAccepted) reloadOnce();
  });
}

if ('serviceWorker' in navigator) {
  navigator.serviceWorker.addEventListener('controllerchange', () => {
    if (updateAccepted) reloadOnce();
  });
}

async function storeOfflineStrings() {
  if (!window.caches) return;
  const read = (name) => document.querySelector(`meta[name="offline-${name}"]`)?.content || '';
  const strings = {
    lang: document.documentElement.lang || 'en',
    dir: document.documentElement.dir || 'ltr',
    theme: Array.from(document.documentElement.classList).find((name) => /^theme-(dark|light|auto)$/u.test(name))?.slice(6) || 'dark',
    title: read('title'),
    heading: read('heading'),
    message: read('message'),
    unavailable_title: read('unavailable-title'),
    unavailable_heading: read('unavailable-heading'),
    unavailable_message: read('unavailable-message'),
    reload: read('reload')
  };
  const cache = await caches.open('scourli-offline-strings');
  await cache.put('/offline-strings.json', new Response(JSON.stringify(strings), {
    headers: { 'Content-Type': 'application/json' }
  }));
}

function postOfflineVariant(registration) {
  const meta = document.querySelector('meta[name="offline-variant"]');
  const variant = meta?.content || '';
  if (!navigator.onLine || !/^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$/u.test(variant)) return;
  const worker = navigator.serviceWorker.controller || registration?.active;
  worker?.postMessage({ type: 'OFFLINE_VARIANT', variant });
}

function postOfflineState(registration) {
  const worker = navigator.serviceWorker.controller || registration?.active;
  worker?.postMessage({ type: 'OFFLINE_STATE', online: navigator.onLine });
}

function registerServiceWorker() {
  if (!('serviceWorker' in navigator)) return;
  window.addEventListener('load', async () => {
    const required = document.querySelector('meta[name="service-worker"][content="required"]') !== null;
    if (!isInstalledApp() && !required) {
      await removeServiceWorkers();
      return;
    }
    try {
      const registration = await navigator.serviceWorker.register('/sw.js', {
        scope: '/',
        updateViaCache: 'none'
      });
      activeRegistration = registration;
      if (navigator.onLine) {
        postOfflineVariant(registration);
        storeOfflineStrings().catch(() => {});
      }
      postOfflineState(registration);
      const checkForUpdate = () => registration.update().catch(() => {});
      checkForUpdate();
      document.addEventListener('visibilitychange', () => {
        if (document.visibilityState === 'visible') checkForUpdate();
      });
      window.addEventListener('online', checkForUpdate);
      window.setInterval(checkForUpdate, 60 * 60 * 1000);
      if (registration.waiting && navigator.serviceWorker.controller) {
        updateAccepted = true;
        registration.waiting.postMessage({ type: 'SKIP_WAITING' });
        window.setTimeout(reloadOnce, 5000);
      }
      window.addEventListener('offline', () => {
        postOfflineState(activeRegistration);
        const template = document.getElementById('offline-indicator-template');
        if (template && !document.querySelector('[data-offline-indicator]')) {
          const indicator = template.content.firstElementChild.cloneNode(true);
          indicator.dataset.offlineIndicator = 'true';
          document.body.prepend(indicator);
        }
      });
      window.addEventListener('online', () => {
        postOfflineState(activeRegistration);
        document.querySelector('[data-offline-indicator]')?.remove();
      });
      registration.addEventListener('updatefound', () => {
        const worker = registration.installing;
        if (!worker) return;
        worker.addEventListener('statechange', () => {
          if (worker.state === 'installed' && navigator.serviceWorker.controller) {
            showUpdateNotification(registration.waiting || worker);
          }
        });
      });
    } catch (error) {
      console.error('SW registration failed:', error);
    }
  });
}

async function removeServiceWorkers() {
  try {
    const registrations = await navigator.serviceWorker.getRegistrations();
    await Promise.all(registrations.map((registration) => registration.unregister()));
    const names = await caches.keys();
    await Promise.all(names.filter((name) => name.startsWith('scourli-')).map((name) => caches.delete(name)));
  } catch {}
}

function setupInstallPrompt() {
  const button = document.querySelector('[data-install-action]');
  if (!button) return;

  let installPrompt;
  window.addEventListener('beforeinstallprompt', (event) => {
    event.preventDefault();
    installPrompt = event;
    button.hidden = false;
  });
  button.addEventListener('click', async () => {
    if (!installPrompt) return;
    await installPrompt.prompt();
    installPrompt = null;
    button.hidden = true;
  });
  window.addEventListener('appinstalled', () => {
    installPrompt = null;
    button.hidden = true;
  });
}

function setupNavigationOverflow() {
  const navigation = document.querySelector('[data-js-nav-overflow], #navigation');
  if (!navigation) return;
  const root = document.documentElement;
  const update = () => {
    if (!window.matchMedia('(min-width: 768px)').matches) {
      root.classList.remove('nav-collapsed');
      return;
    }
    root.classList.remove('nav-collapsed');
    root.classList.toggle('nav-collapsed', navigation.scrollWidth > navigation.clientWidth);
  };
  update();
  if (window.ResizeObserver) {
    const observer = new ResizeObserver(update);
    observer.observe(navigation.parentElement || navigation);
  }
  window.addEventListener('resize', update, { passive: true });
}

function setupNavigationKeyboard() {
  const toggle = document.querySelector('#nav-toggle');
  const panel = document.querySelector('#nav-panel');
  if (!toggle || !panel) return;

  const links = () => Array.from(panel.querySelectorAll('a[href],button:not([disabled]),[tabindex]:not([tabindex="-1"])'));
  toggle.addEventListener('change', () => {
    if (toggle.checked) links()[0]?.focus();
    else toggle.focus();
  });

  document.addEventListener('keydown', (event) => {
    if (!toggle.checked) return;
    if (event.key === 'Escape') {
      event.preventDefault();
      toggle.checked = false;
      toggle.focus();
      return;
    }
    if (event.key !== 'Tab') return;
    const items = links();
    if (items.length === 0) {
      event.preventDefault();
      toggle.focus();
      return;
    }
    const first = items[0];
    const last = items[items.length - 1];
    if (event.shiftKey && (document.activeElement === first || document.activeElement === toggle)) {
      event.preventDefault();
      last.focus();
    } else if (!event.shiftKey && document.activeElement === last) {
      event.preventDefault();
      first.focus();
    }
  });
}

// PROJECT_FEATURES_BEGIN
// IDEA FEATURE: Health page refresh
function setupHealthRefresh() {
  const mount = document.getElementById('health-auto-refresh');
  const template = document.getElementById('health-auto-refresh-template');
  if (!mount || !template) return;

  mount.append(template.content.cloneNode(true));
  const countdown = mount.querySelector('#countdown');
  const toggle = mount.querySelector('[data-health-refresh-toggle]');
  if (!countdown || !toggle) return;

  const reducedMotion = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
  let remaining = 30;
  let paused = reducedMotion;
  const update = () => {
    countdown.textContent = String(remaining);
    toggle.textContent = paused ? toggle.dataset.resumeLabel : toggle.dataset.pauseLabel;
    toggle.setAttribute('aria-pressed', String(paused));
  };
  toggle.addEventListener('click', () => {
    paused = !paused;
    update();
  });
  update();
  window.setInterval(() => {
    if (paused) return;
    remaining -= 1;
    if (remaining <= 0) {
      window.location.reload();
      return;
    }
    update();
  }, 1000);
}

// IDEA FEATURE: Keyboard shortcuts
function setupKeyboardShortcuts() {
  if (document.documentElement.dataset.keyboardShortcuts !== 'true') return;
  const helpDialog = document.getElementById('keyboard-help-modal');
  const resultSelector = '.result-item, .search-result, [data-keyboard-result]';
  let selectedIndex = -1;
  let pendingG = false;
  let pendingGTimer;

  function results() {
    return Array.from(document.querySelectorAll(resultSelector)).filter((result) => !result.hidden);
  }

  function selectResult(index) {
    const items = results();
    if (!items.length) return;
    selectedIndex = Math.max(0, Math.min(index, items.length - 1));
    items.forEach((item, itemIndex) => {
      item.classList.toggle('is-keyboard-selected', itemIndex === selectedIndex);
      if (itemIndex === selectedIndex) item.setAttribute('aria-current', 'true');
      else item.removeAttribute('aria-current');
    });
    items[selectedIndex].scrollIntoView?.({ block: 'nearest' });
  }

  function activateResult(openInNewTab = false) {
    const item = results()[selectedIndex];
    const link = item?.querySelector('a[href]');
    if (!link) return;
    if (openInNewTab) window.open(link.href, '_blank', 'noopener,noreferrer');
    else link.click();
  }

  document.addEventListener('keydown', (event) => {
    if (event.key === 'Escape') {
      if (helpDialog?.open) {
        helpDialog.close();
        return;
      }
      const active = document.activeElement;
      if (active instanceof HTMLInputElement || active instanceof HTMLTextAreaElement) {
        if (active.value) active.value = '';
        active.blur();
        event.preventDefault();
      }
      return;
    }

    const target = event.target;
    if (target instanceof HTMLElement && (target.isContentEditable || target.matches('input, textarea, select, button, [role="textbox"]'))) return;

    if (event.key === '/') {
      const input = document.querySelector('.search-input');
      if (input) {
        event.preventDefault();
        input.focus();
      }
      return;
    }
    if (event.key === 's') {
      const settingsLink = document.querySelector('.site-header-actions a[href$="/server/preferences"]');
      if (settingsLink) settingsLink.click();
      return;
    }
    if (event.key === '?' && helpDialog?.showModal) {
      event.preventDefault();
      if (!helpDialog.open) helpDialog.showModal();
      return;
    }
    if (event.key === 't') {
      const themeForm = document.querySelector('.theme-toggle-form');
      if (themeForm) {
        event.preventDefault();
        themeForm.requestSubmit();
      }
      return;
    }
    const items = results();
    if (event.key === 'j' && items.length) {
      selectResult(selectedIndex + 1);
      return;
    }
    if (event.key === 'k' && items.length) {
      selectResult(selectedIndex < 0 ? 0 : selectedIndex - 1);
      return;
    }
    if (event.key === 'g') {
      if (pendingG) selectResult(0);
      pendingG = true;
      window.clearTimeout(pendingGTimer);
      pendingGTimer = window.setTimeout(() => { pendingG = false; }, 500);
      return;
    }
    if (event.key === 'G' && items.length) {
      selectResult(items.length - 1);
      return;
    }
    if (event.key === 'Enter' && selectedIndex >= 0) {
      event.preventDefault();
      activateResult();
      return;
    }
    if ((event.key === 'o' || event.key === 'O') && selectedIndex >= 0) {
      event.preventDefault();
      activateResult(event.key === 'O' || event.shiftKey);
      return;
    }
    if (/^[1-9]$/.test(event.key)) {
      const index = Number(event.key) - 1;
      if (index < items.length) {
        selectResult(index);
        activateResult(event.shiftKey);
      }
      return;
    }
    if (event.key === 'h') document.querySelector('.pagination-prev')?.click();
    if (event.key === 'l') document.querySelector('.pagination-next')?.click();
  });
}

setupDialogTriggers();
registerServiceWorker();
setupBootRecovery();
setupHealthRefresh();
setupInstallPrompt();
setupNavigationOverflow();
setupNavigationKeyboard();

// PROJECT_FEATURE_INITIALIZERS
setupKeyboardShortcuts();
