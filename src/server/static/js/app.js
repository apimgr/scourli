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
      else showToast(document.documentElement.dataset.updateAvailable || 'Update available. Reload when ready.', 'info');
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

const openSearchURL = document.getElementById('opensearch-url');
const openSearchName = document.getElementById('custom-engine-name');
if (openSearchURL && openSearchName) {
  const updateOpenSearchURL = () => {
    const url = new URL(openSearchURL.dataset.baseUrl, window.location.href);
    const name = openSearchName.value.trim();
    if (name) url.searchParams.set('name', name);
    openSearchURL.textContent = url.href;
  };
  openSearchName.addEventListener('input', updateOpenSearchURL);
}

function copyValue(button) {
  const targetID = button.dataset.copyTarget;
  const target = targetID ? document.getElementById(targetID) : button.closest('.code-block')?.querySelector('.copy-value');
  const value = button.dataset.copy || (target ? target.textContent.trim() : '');
  if (!value || !navigator.clipboard || !navigator.clipboard.writeText) return;

  navigator.clipboard.writeText(value).then(() => {
    button.setAttribute('aria-label', button.dataset.copiedLabel || button.textContent.trim());
    button.classList.add('is-copied');
    window.setTimeout(() => button.classList.remove('is-copied'), 1600);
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
  document.querySelectorAll('[data-js-gallery-open-dialog][aria-controls]').forEach((trigger) => {
    const dialog = document.getElementById(trigger.getAttribute('aria-controls'));
    if (!dialog || typeof dialog.showModal !== 'function') return;
    trigger.addEventListener('click', () => dialog.showModal());
    dialog.addEventListener('click', (event) => {
      if (event.target === dialog && dialog.matches(':modal')) dialog.close();
    });
  });

  document.querySelectorAll('[data-action="cookie-preferences"]').forEach((trigger) => {
    trigger.addEventListener('click', () => {
      const dialog = document.getElementById('cookie-preferences-modal');
      if (dialog && typeof dialog.showModal === 'function') dialog.showModal();
    });
  });
}

function setupImagePreviews() {
  const dialog = document.getElementById('image-preview-dialog');
  if (!dialog) return;
  const title = dialog.querySelector('[data-image-preview-title]');
  const image = dialog.querySelector('[data-image-preview-image]');
  const dimensions = dialog.querySelector('[data-image-preview-dimensions]');
  const source = dialog.querySelector('[data-image-preview-source]');
  const download = dialog.querySelector('[data-image-preview-download]');

  document.addEventListener('click', (event) => {
    const trigger = event.target.closest('[data-image-preview]');
    if (!trigger) return;
    const result = trigger.closest('.image-result');
    if (!result) return;
    const previewURL = result.dataset.previewUrl || trigger.querySelector('img')?.src || '';
    const sourceURL = result.dataset.fullUrl || trigger.href;
    let preview;
    let destination;
    try {
      preview = new URL(previewURL, window.location.href);
      destination = new URL(sourceURL, window.location.href);
    } catch {
      return;
    }
    if (!['https:', 'data:'].includes(preview.protocol) && preview.origin !== window.location.origin) return;
    if (!['https:', 'http:'].includes(destination.protocol)) return;
    event.preventDefault();
    const imageTitle = result.dataset.imageTitle || trigger.querySelector('img')?.alt || '';
    const width = Number(result.dataset.imageWidth);
    const height = Number(result.dataset.imageHeight);
    title.textContent = imageTitle;
    image.alt = imageTitle;
    image.src = preview.href;
    dimensions.textContent = width > 0 && height > 0 ? `${width} × ${height} px` : '';
    source.href = destination.href;
    download.href = preview.href;
    const format = (result.dataset.imageFormat || '').replace(/[^a-z0-9]/giu, '');
    download.download = `${imageTitle || 'image'}${format ? `.${format}` : ''}`;
    dialog.showModal();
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
    title: read('title'),
    heading: read('heading'),
    message: read('message'),
    unavailable_title: read('unavailable-title'),
    unavailable_heading: read('unavailable-heading'),
    unavailable_message: read('unavailable-message'),
    reload: read('reload')
  };
  const cache = await caches.open('search-offline-strings');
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
  navigator.serviceWorker.getRegistrations().then((registrations) => {
    const rootScope = new URL('/', window.location.origin).href;
    return registrations.find((registration) => registration.scope === rootScope) || navigator.serviceWorker.register('/sw.js');
  }).then((registration) => {
    if (navigator.onLine) {
      postOfflineVariant(registration);
      storeOfflineStrings().catch(() => {});
    }
    postOfflineState(registration);
    window.setInterval(() => {
      navigator.serviceWorker.ready.then((ready) => ready.update()).catch(() => {});
    }, 60 * 60 * 1000);
    if (registration.waiting && navigator.serviceWorker.controller) showUpdateNotification(registration.waiting);
    activeRegistration = registration;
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
  }).catch(() => {});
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
  if (!navigation || !window.ResizeObserver) return;
  const observer = new ResizeObserver(() => {
    navigation.classList.toggle('nav-collapsed', navigation.scrollWidth > navigation.clientWidth);
  });
  observer.observe(navigation);
}

function setupSearchSuggestions() {
  const input = document.querySelector('.search-input[list="search-suggestions"]');
  const list = document.getElementById('search-suggestions');
  const template = list?.querySelector('[data-suggestion-template]');
  if (!input || !list || !template) return;
  let timer = 0;
  let request;
  input.addEventListener('input', () => {
    window.clearTimeout(timer);
    if (request) request.abort();
    const query = input.value.trim();
    if (query.length < 2 && !query.startsWith('!')) {
      list.querySelectorAll('option:not([data-suggestion-template])').forEach((option) => option.remove());
      return;
    }
    list.querySelectorAll('option:not([data-suggestion-template])').forEach((option) => option.remove());
    if (query.startsWith('!')) {
      customBangs().filter((bang) => bang.shortcut.toLowerCase().startsWith(query.slice(1).toLowerCase())).forEach((bang) => {
        const option = template.cloneNode(false);
        option.removeAttribute('data-suggestion-template');
        option.value = `!${bang.shortcut} `;
        option.label = bang.name;
        list.appendChild(option);
      });
    }
    timer = window.setTimeout(async () => {
      request = new AbortController();
      const base = applicationBasePath();
      const endpoint = new URL(`${base}/autocomplete`, window.location.origin);
      endpoint.searchParams.set('q', query);
      try {
        const response = await fetchWithTimeout(endpoint, { signal: request.signal, credentials: 'same-origin' });
        if (!response.ok) return;
        const result = await response.json();
        const suggestions = result && result.ok && Array.isArray(result.data) ? result.data : [];
        suggestions.slice(0, 10).forEach((suggestion) => {
          if (typeof suggestion !== 'string') return;
          if (Array.from(list.options).some((option) => option.value === suggestion)) return;
          const option = template.cloneNode(false);
          option.removeAttribute('data-suggestion-template');
          option.value = suggestion;
          list.appendChild(option);
        });
      } catch (error) {
        if (error.name !== 'AbortError') return;
      }
    }, 180);
  });
}

const CUSTOM_BANGS_KEY = 'search_custom_bangs';

function customBangs() {
  try {
    const value = JSON.parse(localStorage.getItem(CUSTOM_BANGS_KEY) || '[]');
    return Array.isArray(value) ? value.filter((bang) => bang && typeof bang.shortcut === 'string' && typeof bang.name === 'string' && typeof bang.url === 'string') : [];
  } catch {
    return [];
  }
}

function setupCustomBangs() {
  const list = document.getElementById('custom-bangs-list');
  const items = document.getElementById('custom-bangs-items');
  const empty = document.getElementById('custom-bangs-empty-state');
  const template = document.getElementById('custom-bang-item-template');
  const form = document.getElementById('add-custom-bang');
  const status = document.getElementById('custom-bang-status');
  if (!list || !items || !empty || !template || !form || !status) return;

  const read = customBangs;
  const render = () => {
    const bangs = read();
    items.replaceChildren(...bangs.map((bang) => {
      const item = template.content.firstElementChild.cloneNode(true);
      item.dataset.shortcut = bang.shortcut;
      item.querySelector('[data-bang-name]').textContent = bang.name;
      item.querySelector('[data-bang-shortcut]').textContent = `!${bang.shortcut}`;
      item.querySelector('[data-bang-category]').textContent = bang.category || '';
      return item;
    }));
    list.hidden = false;
    empty.hidden = bangs.length > 0;
  };
  const report = (label) => {
    status.textContent = label;
    status.hidden = !label;
  };
  const showForm = (bang) => {
    form.hidden = false;
    form.elements.shortcut.value = bang?.shortcut || '';
    form.elements.name.value = bang?.name || '';
    form.elements.url.value = bang?.url || '';
    form.elements.category.value = bang?.category || 'custom';
    form.dataset.editShortcut = bang?.shortcut || '';
    form.querySelector('[type="submit"]').textContent = bang
      ? form.querySelector('[type="submit"]').dataset.updateLabel
      : form.querySelector('[type="submit"]').dataset.addLabel;
    form.elements.shortcut.focus();
  };

  document.querySelectorAll('#custom-bangs-empty-state a, #add-custom-bang-link').forEach((link) => {
    link.addEventListener('click', (event) => {
      event.preventDefault();
      showForm();
    });
  });
  form.querySelector('[data-bang-cancel]')?.addEventListener('click', () => {
    form.hidden = true;
    form.reset();
    delete form.dataset.editShortcut;
    form.querySelector('[type="submit"]').textContent = form.querySelector('[type="submit"]').dataset.addLabel;
  });
  items.addEventListener('click', (event) => {
    const item = event.target.closest('.custom-bang-item');
    if (!item) return;
    const bang = read().find((entry) => entry.shortcut === item.dataset.shortcut);
    if (!bang) return;
    if (event.target.closest('[data-bang-edit]')) showForm(bang);
    if (event.target.closest('[data-bang-delete]')) {
      const updated = read().filter((entry) => entry.shortcut !== bang.shortcut);
      try {
        localStorage.setItem(CUSTOM_BANGS_KEY, JSON.stringify(updated));
        render();
        report(status.dataset.deletedLabel);
      } catch {
        report(status.dataset.storageError);
      }
    }
  });
  form.addEventListener('submit', (event) => {
    event.preventDefault();
    const data = new FormData(form);
    const bang = {
      shortcut: String(data.get('shortcut') || '').trim().toLowerCase(),
      name: String(data.get('name') || '').trim(),
      url: String(data.get('url') || '').trim(),
      category: String(data.get('category') || 'custom').trim() || 'custom'
    };
    let destination;
    try {
      if (!bang.url.includes('{query}')) throw new Error('Invalid URL template');
      destination = new URL(bang.url.replaceAll('{query}', 'search'));
      if (!['http:', 'https:'].includes(destination.protocol) || destination.username || destination.password) throw new Error('Invalid URL template');
    } catch {
      form.elements.url.setCustomValidity(status.dataset.invalidLabel || '');
      form.elements.url.reportValidity();
      return;
    }
    form.elements.url.setCustomValidity('');
    const oldShortcut = form.dataset.editShortcut;
    const bangs = read();
    if (bangs.some((entry) => entry.shortcut === bang.shortcut && entry.shortcut !== oldShortcut)) {
      report(status.dataset.duplicateLabel);
      form.elements.shortcut.focus();
      return;
    }
    const updated = bangs.filter((entry) => entry.shortcut !== oldShortcut);
    updated.push(bang);
    try {
      localStorage.setItem(CUSTOM_BANGS_KEY, JSON.stringify(updated));
      render();
      form.hidden = true;
      form.reset();
      report(oldShortcut ? status.dataset.updatedLabel : status.dataset.addedLabel);
    } catch {
      report(status.dataset.storageError);
    }
  });
  form.elements.url.addEventListener('input', () => form.elements.url.setCustomValidity(''));
  render();
}

const SEARCH_HISTORY_KEY = 'search_history';

function setupSearchHistory() {
  const section = document.querySelector('[data-js-search-history-section]');
  const list = document.getElementById('search-history-list');
  const enabled = document.documentElement.dataset.saveHistory === 'true';
  const read = () => {
    if (!enabled) return [];
    try {
      const value = JSON.parse(localStorage.getItem(SEARCH_HISTORY_KEY) || '[]');
      return Array.isArray(value) ? value.filter((entry) => entry && typeof entry.query === 'string' && typeof entry.category === 'string') : [];
    } catch {
      return [];
    }
  };
  if (!enabled) {
    try { localStorage.removeItem(SEARCH_HISTORY_KEY); } catch {}
  }

  const resultPage = document.querySelector('[data-search-results]');
  const query = resultPage?.dataset.query?.trim();
  if (enabled && query) {
    const category = resultPage.dataset.category || 'general';
    const entries = read().filter((entry) => entry.query !== query || entry.category !== category);
    entries.unshift({ query, category });
    try { localStorage.setItem(SEARCH_HISTORY_KEY, JSON.stringify(entries.slice(0, 10))); } catch {}
  }

  if (section && list) {
      const base = applicationBasePath();
    const template = document.getElementById('search-history-item-template');
    read().forEach((entry) => {
      if (!template) return;
      const item = template.content.firstElementChild.cloneNode(true);
      const link = item.querySelector('a');
      const url = new URL(`${base}/search`, window.location.origin);
      url.searchParams.set('q', entry.query);
      url.searchParams.set('category', entry.category);
      link.href = url.pathname + url.search;
      link.className = 'search-history-link';
      link.textContent = entry.query;
      list.appendChild(item);
    });
    section.hidden = list.childElementCount === 0;
  }

  document.getElementById('clear-search-history')?.addEventListener('click', () => {
    try { localStorage.removeItem(SEARCH_HISTORY_KEY); } catch {}
    if (list) list.replaceChildren();
    if (section) section.hidden = true;
  });
}

function setupCustomBangSearch() {
  document.querySelectorAll('.search-form').forEach((form) => {
    form.addEventListener('submit', (event) => {
      const input = form.querySelector('[name="q"]');
      const match = input?.value.trim().match(/^!([\w-]+)(?:\s+(.*))?$/u);
      if (!match) return;
      const bang = customBangs().find((entry) => entry.shortcut.toLowerCase() === match[1].toLowerCase());
      if (!bang) return;
      let destination;
      try {
        destination = new URL(bang.url.replaceAll('{query}', encodeURIComponent(match[2] || '')));
      } catch {
        return;
      }
      if (!['http:', 'https:'].includes(destination.protocol) || destination.username || destination.password) return;
      event.preventDefault();
      window.location.assign(destination.href);
    });
  });
}

function setupInfiniteScroll() {
  const root = document.querySelector('[data-search-results][data-infinite-scroll="true"]');
  const list = root?.querySelector('#results-container');
  const navigation = root?.querySelector('.pagination');
  const trigger = root?.querySelector('#scroll-trigger');
  const loading = root?.querySelector('#loading-indicator');
  const end = root?.querySelector('#end-indicator');
  if (!root || !list || !navigation || !trigger || !('IntersectionObserver' in window)) return;

  let next = navigation.querySelector('.pagination-next');
  if (!next) return;
  let busy = false;
  const observer = new IntersectionObserver((entries) => {
    if (entries.some((entry) => entry.isIntersecting)) loadNextPage();
  }, { rootMargin: '240px 0px' });

  async function loadNextPage() {
    if (busy || !next) return;
    busy = true;
    navigation.hidden = true;
    loading?.classList.remove('hidden');
    try {
      const response = await fetchWithTimeout(next.href, { credentials: 'same-origin' });
      if (!response.ok || response.redirected) throw new Error('Unable to load another page');
      const page = new DOMParser().parseFromString(await response.text(), 'text/html');
      const newResults = page.querySelector('#results-container')?.children || [];
      if (!newResults.length) throw new Error('No results were returned');
      Array.from(newResults).forEach((result) => list.appendChild(document.importNode(result, true)));
      const updatedNavigation = page.querySelector('.pagination');
      const nextPage = updatedNavigation?.querySelector('.pagination-next');
      if (nextPage) {
        next.href = nextPage.href;
        navigation.hidden = false;
      } else {
        next = null;
        observer.unobserve(trigger);
        if (end) end.classList.remove('hidden');
      }
    } catch {
      navigation.hidden = false;
      showToast(root.dataset.moreError || '', 'error');
      observer.unobserve(trigger);
    } finally {
      loading?.classList.add('hidden');
      busy = false;
    }
  }

  observer.observe(trigger);
}

function setupVideoPreviews() {
  const previewPreferenceDisabled = () => document.cookie.split(';').some((cookie) => {
    const [name, ...parts] = cookie.trim().split('=');
    return name === 'search_pref_video_previews' && decodeURIComponent(parts.join('=')) === '0';
  });
  const isMobile = () => window.matchMedia('(max-width: 767px)').matches;
  const maxPreviewSeconds = 10;
  let activePreview;
  let lastMobileTap;

  function previewURL(result) {
    const rawURL = result?.dataset.videoPreviewUrl || '';
    if (!rawURL) return null;
    try {
      const url = new URL(rawURL, window.location.href);
      if (url.origin !== window.location.origin || url.username || url.password || !/\.(?:mp4|webm)$/iu.test(url.pathname)) return null;
      return url;
    } catch {
      return null;
    }
  }

  function hide() {
    if (!activePreview) return;
    window.clearTimeout(activePreview.timer);
    activePreview.video.pause();
    activePreview.video.removeAttribute('src');
    activePreview.video.load();
    activePreview.container.remove();
    activePreview = null;
  }

  function show(result) {
    if (previewPreferenceDisabled() || window.matchMedia('(prefers-reduced-motion: reduce)').matches) return false;
    const source = previewURL(result);
    const thumbnail = result?.querySelector('.video-thumbnail-container');
    if (!source || !thumbnail) return false;
    hide();

    const video = document.createElement('video');
    video.className = 'video-preview-video';
    video.muted = true;
    video.defaultMuted = true;
    video.playsInline = true;
    video.preload = 'none';
    video.tabIndex = -1;
    video.setAttribute('aria-hidden', 'true');
    video.src = source.href;

    const container = document.createElement('div');
    container.id = 'video-preview-container';
    container.className = 'video-preview-container video-preview-container--inline is-visible visible';
    const label = result.querySelector('.video-title')?.textContent.trim() || '';
    const progress = document.createElement('progress');
    progress.className = 'video-preview-progress';
    progress.max = 100;
    progress.value = 0;
    progress.setAttribute('role', 'progressbar');
    progress.setAttribute('aria-valuemin', '0');
    progress.setAttribute('aria-valuemax', '100');
    progress.setAttribute('aria-valuenow', '0');
    if (label) progress.setAttribute('aria-label', label);
    container.append(video, progress);
    thumbnail.appendChild(container);

    const declaredDuration = Number(result.dataset.videoDuration);
    const limit = Math.min(maxPreviewSeconds, Number.isFinite(declaredDuration) && declaredDuration > 0 ? declaredDuration : maxPreviewSeconds);
    const state = { result, video, container, progress, limit, timer: null };
    activePreview = state;
    video.addEventListener('timeupdate', () => {
      if (activePreview !== state) return;
      if (video.currentTime >= limit) {
        video.currentTime = 0;
        video.play().catch(() => hide());
      }
      const percent = Math.max(0, Math.min(100, (video.currentTime / limit) * 100));
      progress.value = percent;
      progress.setAttribute('aria-valuenow', String(Math.round(percent)));
    });
    video.addEventListener('error', () => {
      if (activePreview === state) hide();
    }, { once: true });
    state.timer = window.setTimeout(hide, maxPreviewSeconds * 1000);
    video.play().catch(hide);
    return true;
  }

  window.VideoPreview = Object.freeze({ show });

  document.addEventListener('mouseenter', (event) => {
    if (isMobile()) return;
    const result = event.target.closest?.('.video-result');
    if (result) show(result);
  }, true);

  document.addEventListener('mouseleave', (event) => {
    if (!activePreview || isMobile()) return;
    const result = event.target.closest?.('.video-result');
    if (result === activePreview.result && !result.contains(event.relatedTarget)) hide();
  }, true);

  document.addEventListener('focusin', (event) => {
    if (!isMobile()) {
      const result = event.target.closest?.('.video-result');
      if (result) show(result);
    }
  });

  document.addEventListener('focusout', (event) => {
    const result = event.target.closest?.('.video-result');
    if (result && result === activePreview?.result && !result.contains(event.relatedTarget)) hide();
  });

  document.addEventListener('click', (event) => {
    const link = event.target.closest?.('.video-thumbnail-link');
    const result = link?.closest('.video-result');
    if (!result || !isMobile() || previewPreferenceDisabled() || event.detail === 0) return;
    if (activePreview?.result === result) {
      hide();
      lastMobileTap = null;
      return;
    }
    if (show(result)) {
      event.preventDefault();
      lastMobileTap = { result, at: Date.now() };
    }
  });

  document.addEventListener('touchstart', (event) => {
    const thumbnail = event.target.closest?.('.video-thumbnail-container');
    const result = thumbnail?.closest('.video-result');
    if (!thumbnail || !result || !isMobile() || previewPreferenceDisabled()) return;
    const now = Date.now();
    if (!activePreview || activePreview.result !== result) {
      if (!show(result)) return;
      lastMobileTap = { result, at: now };
      event.preventDefault();
    }
    const touch = event.touches[0];
    if (touch) activePreview.touchStartX = touch.clientX;
  }, { passive: false });

  document.addEventListener('touchmove', (event) => {
    if (!activePreview || !isMobile()) return;
    const thumbnail = event.target.closest?.('.video-thumbnail-container');
    if (thumbnail !== activePreview.container.parentElement) return;
    const touch = event.touches[0];
    const bounds = thumbnail.getBoundingClientRect();
    if (!touch || bounds.width <= 0) return;
    const fraction = Math.max(0, Math.min(1, (touch.clientX - bounds.left) / bounds.width));
    activePreview.video.currentTime = fraction * activePreview.limit;
    activePreview.progress.value = fraction * 100;
    activePreview.progress.setAttribute('aria-valuenow', String(Math.round(fraction * 100)));
    event.preventDefault();
  }, { passive: false });

  document.addEventListener('touchend', (event) => {
    if (!activePreview || !isMobile()) return;
    const touch = event.changedTouches?.[0];
    if (touch && activePreview.touchStartX !== undefined && Math.abs(touch.clientX - activePreview.touchStartX) > 8) {
      lastMobileTap = null;
    }
    delete activePreview.touchStartX;
  });
}

function setupRelatedSearches() {
  const root = document.querySelector('[data-search-results]');
  const template = document.getElementById('related-searches-template');
  const itemTemplate = document.getElementById('related-search-item-template');
  const target = root?.querySelector('.pagination') || root?.querySelector('#scroll-trigger') || root?.querySelector('#results-container');
  const query = root?.dataset.query?.trim();
  if (!root || !template || !itemTemplate || !target || !query) return;
  const apiBase = (document.documentElement.dataset.apiBase || '').replace(/\/+$/u, '');
  if (!apiBase) return;
  const url = new URL(`${apiBase}/search/related`, window.location.origin);
  url.searchParams.set('q', query);
  url.searchParams.set('limit', '8');
  fetchWithTimeout(url, { credentials: 'same-origin' }).then(async (response) => {
    if (!response.ok) return;
    const result = await response.json();
    const suggestions = result?.ok && Array.isArray(result.data?.suggestions) ? result.data.suggestions : [];
    if (!suggestions.length) return;
    const section = template.content.firstElementChild.cloneNode(true);
    section.querySelector('[data-related-heading]').textContent = root.dataset.relatedLabel || '';
    const list = section.querySelector('.related-list');
    list.replaceChildren(...suggestions.slice(0, 8).filter((value) => typeof value === 'string').map((suggestion) => {
      const item = itemTemplate.content.firstElementChild.cloneNode(true);
      const link = item.querySelector('a');
      const queryText = item.querySelector('[data-related-query]');
      const search = new URL(`${applicationBasePath()}/search`, window.location.origin);
      search.searchParams.set('q', suggestion);
      search.searchParams.set('category', root.dataset.category || 'general');
      link.href = search.pathname + search.search;
      queryText.textContent = suggestion;
      return item;
    }));
    target.before(section);
  }).catch(() => {});
}

function evaluateArithmetic(source) {
  const input = source.replace(/\s+/gu, '');
  const tokens = input.match(/(?:\d+(?:\.\d*)?|\.\d+)|[()+\-*/]/gu) || [];
  if (!input || tokens.join('') !== input) return null;
  let cursor = 0;
  const primary = () => {
    const token = tokens[cursor++];
    if (token === '(') {
      const value = expression();
      if (tokens[cursor++] !== ')') throw new Error('Invalid expression');
      return value;
    }
    const value = Number(token);
    if (!Number.isFinite(value)) throw new Error('Invalid expression');
    return value;
  };
  const unary = () => {
    if (tokens[cursor] === '+') { cursor++; return unary(); }
    if (tokens[cursor] === '-') { cursor++; return -unary(); }
    return primary();
  };
  const product = () => {
    let value = unary();
    while (tokens[cursor] === '*' || tokens[cursor] === '/') {
      const operator = tokens[cursor++];
      const right = unary();
      if (operator === '/' && right === 0) throw new Error('Invalid expression');
      value = operator === '*' ? value * right : value / right;
    }
    return value;
  };
  const expression = () => {
    let value = product();
    while (tokens[cursor] === '+' || tokens[cursor] === '-') {
      const operator = tokens[cursor++];
      const right = product();
      value = operator === '+' ? value + right : value - right;
    }
    return value;
  };
  try {
    const result = expression();
    return cursor === tokens.length && Number.isFinite(result) ? result : null;
  } catch {
    return null;
  }
}

function openWidgetNotes() {
  return new Promise((resolve, reject) => {
    const request = indexedDB.open('search-offline-data', 1);
    request.onupgradeneeded = () => {
      if (!request.result.objectStoreNames.contains('widgets')) request.result.createObjectStore('widgets');
    };
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => reject(request.error);
  });
}

async function setupWidgetNotes(widget) {
  const textarea = widget.querySelector('[data-widget-notes]');
  if (!textarea) return false;
  const error = widget.querySelector('[data-notes-error]');
  let legacyNotes = '';
  let hasLegacyNotes = false;
  try {
    const legacy = JSON.parse(localStorage.getItem('search_widget_notes') || '{}');
    if (typeof legacy.notes === 'string') {
      legacyNotes = legacy.notes;
      hasLegacyNotes = true;
    }
  } catch {}
  try {
    const database = await openWidgetNotes();
    const transaction = database.transaction('widgets', 'readonly');
    const request = transaction.objectStore('widgets').get('notes');
    const value = await new Promise((resolve, reject) => {
      request.onsuccess = () => resolve(request.result);
      request.onerror = () => reject(request.error);
    });
    textarea.value = typeof value === 'string' ? value : legacyNotes;
    textarea.hidden = false;
    if (hasLegacyNotes) {
      try {
        if (typeof value !== 'string') {
          const migration = database.transaction('widgets', 'readwrite');
          migration.objectStore('widgets').put(legacyNotes, 'notes');
          await new Promise((resolve, reject) => {
            migration.oncomplete = resolve;
            migration.onerror = () => reject(migration.error);
            migration.onabort = () => reject(migration.error);
          });
        }
        localStorage.removeItem('search_widget_notes');
      } catch {
        error.hidden = false;
      }
    }
    let timer;
    textarea.addEventListener('input', () => {
      window.clearTimeout(timer);
      timer = window.setTimeout(() => {
        const write = database.transaction('widgets', 'readwrite');
        write.objectStore('widgets').put(textarea.value, 'notes');
        write.onerror = write.onabort = () => { error.hidden = false; };
      }, 250);
    });
    return true;
  } catch {
    textarea.value = legacyNotes;
    textarea.hidden = false;
    error.hidden = false;
    return true;
  }
}

function setupWidgetQuicklinks(widget) {
  const list = widget.querySelector('[data-widget-links]');
  const form = widget.querySelector('[data-widget-quicklink-form]');
  const template = document.getElementById('quicklink-item-template');
  const empty = widget.querySelector('[data-widget-empty]');
  if (!list || !form || !template || !empty) return false;
  const render = () => {
    let links = [];
    try {
      const stored = JSON.parse(localStorage.getItem('search_quicklinks') || '[]');
      if (Array.isArray(stored)) links = stored.filter((entry) => entry && typeof entry.name === 'string' && typeof entry.url === 'string');
    } catch {
      empty.textContent = form.dataset.storageError;
      empty.hidden = false;
      return;
    }
    list.replaceChildren(...links.map((entry, index) => {
      const item = template.content.firstElementChild.cloneNode(true);
      const link = item.querySelector('a');
      const name = item.querySelector('[data-quicklink-name]');
      link.href = entry.url;
      link.rel = 'noopener noreferrer';
      link.target = '_blank';
      name.textContent = entry.name;
      item.querySelector('[data-quicklink-delete]').dataset.index = String(index);
      return item;
    }));
    list.hidden = links.length === 0;
    empty.textContent = form.dataset.emptyLabel;
    empty.hidden = links.length !== 0;
    form.hidden = false;
  };
  form.addEventListener('submit', (event) => {
    event.preventDefault();
    const name = form.elements.name.value.trim();
    let url;
    try { url = new URL(form.elements.url.value); } catch { return; }
    if (!['http:', 'https:'].includes(url.protocol) || url.username || url.password) {
      form.elements.url.setCustomValidity(form.dataset.invalidLabel);
      form.elements.url.reportValidity();
      return;
    }
    form.elements.url.setCustomValidity('');
    let links = [];
    try {
      const stored = JSON.parse(localStorage.getItem('search_quicklinks') || '[]');
      if (Array.isArray(stored)) links = stored;
      links.push({ name, url: url.href });
      localStorage.setItem('search_quicklinks', JSON.stringify(links.slice(0, 20)));
      form.reset();
      render();
    } catch {
      empty.textContent = form.dataset.storageError;
      empty.hidden = false;
    }
  });
  form.elements.url.addEventListener('input', () => form.elements.url.setCustomValidity(''));
  list.addEventListener('click', (event) => {
    const button = event.target.closest('[data-quicklink-delete]');
    if (!button) return;
    try {
      const links = JSON.parse(localStorage.getItem('search_quicklinks') || '[]');
      if (Array.isArray(links)) {
        links.splice(Number(button.dataset.index), 1);
        localStorage.setItem('search_quicklinks', JSON.stringify(links));
      }
      render();
    } catch {
      empty.textContent = form.dataset.storageError;
      empty.hidden = false;
    }
  });
  render();
  return true;
}

function setupWidgetCalculator(widget) {
  const form = widget.querySelector('[data-widget-calculator]');
  if (!form) return false;
  const output = form.querySelector('[data-calculator-result]');
  const error = widget.querySelector('[data-calculator-error]');
  form.addEventListener('submit', (event) => {
    event.preventDefault();
    const result = evaluateArithmetic(form.elements.expression.value);
    error.hidden = result !== null;
    if (result !== null) output.value = new Intl.NumberFormat(document.documentElement.lang || 'en', { maximumFractionDigits: 10 }).format(result);
  });
  form.hidden = false;
  return true;
}

function renderWidgetData(widget, data) {
  const list = widget.querySelector('[data-widget-data]');
  const template = document.getElementById('widget-data-item-template');
  const empty = widget.querySelector('[data-widget-empty]');
  if (!list || !template || !data || typeof data !== 'object') return false;
  const visibleEntries = [];
  const flatten = (value, path, depth) => {
    if (value === null || value === undefined) return;
    if (typeof value !== 'object' || depth >= 3) {
      visibleEntries.push([path, typeof value === 'object' ? JSON.stringify(value) : String(value)]);
      return;
    }
    const entries = Array.isArray(value) ? value.map((item, index) => [String(index + 1), item]) : Object.entries(value);
    entries.forEach(([key, nested]) => flatten(nested, path ? `${path} · ${key}` : key, depth + 1));
  };
  flatten(data, '', 0);
  if (!visibleEntries.length) {
    if (empty) empty.hidden = false;
    return true;
  }
  list.replaceChildren(...visibleEntries.slice(0, 20).map(([key, value]) => {
    const item = template.content.firstElementChild.cloneNode(true);
    item.querySelector('[data-widget-key]').textContent = key.replace(/[_-]+/gu, ' ');
    item.querySelector('[data-widget-value]').textContent = value;
    return item;
  }));
  list.hidden = false;
  return true;
}

function setupWeatherLocation(widget, apiBase) {
  const controls = widget.querySelector('template[data-weather-controls]');
  if (controls) widget.querySelector('.widget-content').appendChild(controls.content.cloneNode(true));
  const button = widget.querySelector('[data-weather-fetch]');
  const status = widget.querySelector('[data-weather-status]');
  if (!button || !status) return;
  status.textContent = status.dataset.locationPrompt;
  button.addEventListener('click', () => {
    if (!window.isSecureContext) {
      status.textContent = status.dataset.locationSecure;
      return;
    }
    if (!navigator.geolocation) {
      status.textContent = status.dataset.locationUnsupported;
      return;
    }
    button.disabled = true;
    status.textContent = status.dataset.locationPrompt;
    navigator.geolocation.getCurrentPosition(async (position) => {
      try {
        const url = new URL(`${apiBase}/widgets/weather`, window.location.origin);
        url.searchParams.set('lat', String(position.coords.latitude));
        url.searchParams.set('lon', String(position.coords.longitude));
        const response = await fetchWithTimeout(url, { credentials: 'same-origin' });
        if (!response.ok) throw new Error('Weather request failed');
        const result = await response.json();
        if (!result?.ok || result.data?.error || !renderWidgetData(widget, result.data?.data)) throw new Error('Weather unavailable');
        widget.querySelector('[data-widget-status]').hidden = true;
        status.textContent = status.dataset.locationAcquired;
      } catch {
        status.textContent = widget.querySelector('[data-widget-status]').dataset.unavailableLabel;
      } finally {
        button.disabled = false;
      }
    }, (error) => {
      const messages = {
        1: status.dataset.locationDenied,
        2: status.dataset.locationUnavailable,
        3: status.dataset.locationTimeout
      };
      status.textContent = messages[error.code] || status.dataset.locationFailed;
      button.disabled = false;
    }, { maximumAge: 0, timeout: 10000, enableHighAccuracy: false });
  });
}

function setupHomepageWidgets() {
  const grid = document.getElementById('widget-grid');
  const widgets = grid?.querySelectorAll('[data-widget]');
  if (!widgets?.length) return;
  const apiBase = (document.documentElement.dataset.apiBase || '').replace(/\/+$/u, '');
  widgets.forEach(async (widget) => {
    const type = widget.dataset.widget;
    const status = widget.querySelector('[data-widget-status]');
    if (type === 'weather') setupWeatherLocation(widget, apiBase);
    status.textContent = status.dataset.loadingLabel;
    status.hidden = false;
    let rendered = false;
    if (type === 'clock') {
      const clock = widget.querySelector('[data-widget-clock]');
      const update = () => {
        const now = new Date();
        clock.dateTime = now.toISOString();
        clock.textContent = new Intl.DateTimeFormat(document.documentElement.lang || 'en', { dateStyle: 'full', timeStyle: 'medium' }).format(now);
      };
      update();
      clock.hidden = false;
      window.setInterval(update, 1000);
      rendered = true;
    } else if (type === 'notes') {
      rendered = await setupWidgetNotes(widget);
    } else if (type === 'quicklinks') {
      rendered = setupWidgetQuicklinks(widget);
    } else if (type === 'calculator') {
      rendered = setupWidgetCalculator(widget);
    } else if (apiBase) {
      try {
        const url = new URL(`${apiBase}/widgets/${encodeURIComponent(type)}`, window.location.origin);
        const response = await fetchWithTimeout(url, { credentials: 'same-origin' });
        if (!response.ok) throw new Error('Widget data request failed');
        const result = await response.json();
        if (!result?.ok || result.data?.error) throw new Error('Widget is unavailable');
        rendered = renderWidgetData(widget, result.data?.data);
      } catch {
        status.textContent = status.dataset.unavailableLabel;
        status.hidden = false;
        widget.dataset.loaded = 'true';
        return;
      }
    }
    status.hidden = true;
    if (!rendered) {
      const empty = widget.querySelector('[data-widget-empty]');
      if (empty) empty.hidden = false;
      else {
        status.textContent = status.dataset.unavailableLabel;
        status.hidden = false;
      }
    }
    widget.dataset.loaded = 'true';
  });
}

function updateWordStatistics(input) {
  const section = input.closest('[data-live-word-stats]');
  const table = section?.querySelector('.stats-table');
  if (!table) return;
  const text = input.value;
  const words = text.trim() ? text.trim().split(/\s+/u) : [];
  const encoder = new TextEncoder();
  const normalized = words.map((word) => word.toLowerCase().replace(/^[.,!?;:"'()[\]{}]+|[.,!?;:"'()[\]{}]+$/g, '')).filter(Boolean);
  const unique = new Set(normalized);
  const sentences = (text.match(/[.!?]/g) || []).length || (words.length ? 1 : 0);
  const frequencies = new Map();
  normalized.forEach((word) => {
    if (encoder.encode(word).length > 2) frequencies.set(word, (frequencies.get(word) || 0) + 1);
  });
  const values = [
    encoder.encode(text).length,
    encoder.encode(text.replaceAll(' ', '')).length,
    words.length,
    new Intl.NumberFormat(document.documentElement.lang || 'en', { style: 'percent', minimumFractionDigits: 1, maximumFractionDigits: 1 }).format(words.length ? unique.size / words.length : 0),
    sentences,
    text.split('\n\n').length,
    text.split('\n').length,
    words.length ? words.reduce((total, word) => total + encoder.encode(word).length, 0) / words.length : 0,
    words.length / 200,
    words.length / 150
  ];
  table.querySelectorAll('tbody tr').forEach((row, index) => {
    if (row.cells.length !== 2 || values[index] === undefined) return;
    const value = values[index];
    if (index === 7) {
      const unit = ` ${input.dataset.wordUnitCharacters || ''}`;
      row.cells[1].textContent = `${Number(value).toFixed(1)}${unit}`;
    } else if (index > 7) {
      const amount = value < 1 ? Math.floor(value * 60) : Number(value.toFixed(1));
      const template = value < 1 ? input.dataset.wordTimeSeconds : input.dataset.wordTimeMinutes;
      row.cells[1].textContent = (template || '{time}').replace('{time}', new Intl.NumberFormat(document.documentElement.lang || 'en', { maximumFractionDigits: 1 }).format(amount));
    } else if (index === 3) {
      row.cells[1].textContent = value;
    } else {
      row.cells[1].textContent = new Intl.NumberFormat(document.documentElement.lang || 'en').format(value);
    }
  });

  const list = section.querySelector('.word-freq');
  if (!list) return;
  const template = document.getElementById('word-frequency-item-template');
  if (!template) return;
  const items = Array.from(frequencies.entries()).sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0])).slice(0, 10);
  list.replaceChildren(...items.map(([word, count]) => {
    const item = template.content.firstElementChild.cloneNode(true);
    item.querySelector('[data-word-name]').textContent = word;
    item.querySelector('[data-word-count]').textContent = new Intl.NumberFormat(document.documentElement.lang || 'en').format(count);
    return item;
  }));
}

document.querySelectorAll('[data-live-word-input]').forEach((input) => {
  input.addEventListener('input', () => updateWordStatistics(input));
});

function setupManPageSearch() {
  document.querySelectorAll('[data-man-search]').forEach((input) => input.addEventListener('input', () => document.querySelectorAll('.man-section').forEach((section) => {
    const match = !input.value.trim() || section.textContent.toLocaleLowerCase().includes(input.value.trim().toLocaleLowerCase());
    section.hidden = !match; if (section.matches('details') && match) section.open = true;
  })));
}

function setupChmodCalculator() {
  document.querySelectorAll('.chmod-toggle').forEach((input) => input.addEventListener('change', () => {
    const form = input.form;
    const values = ['owner', 'group', 'other'].map((principal) => ['read', 'write', 'execute'].reduce((mode, permission, index) => mode + (form.elements[`${principal}_${permission}`].checked ? [4, 2, 1][index] : 0), 0));
    const octal = values.join('');
    const output = form.closest('[data-chmod-calculator]');
    output.querySelector('[data-chmod-octal]').textContent = octal; output.querySelector('[data-chmod-symbolic]').textContent = values.map((value) => [4, 2, 1].map((bit, index) => value & bit ? 'rwx'[index] : '-').join('')).join('');
    output.querySelector('[data-chmod-command]').textContent = `chmod ${octal} filename`; output.querySelector('[data-chmod-warning]').hidden = octal !== '777';
  }));
}

function setupArchiveTimeline() {
  document.querySelectorAll('.archive-timeline').forEach((form) => {
    const range = form.querySelector('input[type="range"]'); const select = form.querySelector('select[name="snapshot_id"]'); const output = form.querySelector('output');
    if (!range || !select || !output) return;
    const sync = (index) => { select.selectedIndex = Number(index); range.value = String(select.selectedIndex); output.textContent = select.selectedOptions[0]?.textContent || ''; };
    range.addEventListener('input', () => sync(range.value)); select.addEventListener('change', () => sync(select.selectedIndex));
  });
}

function setupStopwatchTimers() {
  document.addEventListener('click', (event) => {
    const button = event.target.closest('.stopwatch-start, .stopwatch-stop, .stopwatch-reset, .stopwatch-lap, .timer-start, .timer-pause, .timer-reset'); const widget = button?.closest('.stopwatch-widget, .timer-widget');
    if (!button || !widget) return;
    const timer = widget.matches('.timer-widget'); const display = widget.querySelector(timer ? '.timer-display' : '.stopwatch-display');
    const stop = () => window.clearInterval(widget.tick); const update = () => {
      const seconds = timer ? Math.max(0, widget.remaining - Math.floor((Date.now() - widget.started) / 1000)) : Math.floor((widget.elapsed + Date.now() - widget.started) / 1000);
      display.textContent = timer ? `${String(Math.floor(seconds / 60)).padStart(2, '0')}:${String(seconds % 60).padStart(2, '0')}` : new Date(seconds * 1000).toISOString().slice(11, 19);
      if (timer && seconds === 0) { stop(); widget.dispatchEvent(new Event('timercomplete')); widget.querySelector('.timer-start').disabled = false; widget.querySelector('.timer-pause').disabled = true; if (widget.audio) { const tone = widget.audio.createOscillator(); tone.connect(widget.audio.destination); tone.start(); tone.stop(widget.audio.currentTime + 0.15); } }
    };
    if (button.matches('.stopwatch-start, .timer-start')) {
      widget.started = Date.now(); if (timer && window.AudioContext) { widget.audio ||= new AudioContext(); widget.audio.resume().catch(() => {}); }
      if (timer && widget.remaining == null) widget.remaining = Number(widget.dataset.duration); else if (!timer) widget.elapsed ||= 0;
      button.disabled = true; widget.querySelector(timer ? '.timer-pause' : '.stopwatch-stop').disabled = false; if (!timer) widget.querySelector('.stopwatch-reset').disabled = false; widget.tick = window.setInterval(update, 100);
    } else if (button.matches('.stopwatch-stop, .timer-pause')) {
      stop();
      if (timer) widget.remaining = Math.max(0, widget.remaining - Math.floor((Date.now() - widget.started) / 1000)); else widget.elapsed += Date.now() - widget.started;
      widget.started = Date.now();
      button.disabled = true; widget.querySelector(timer ? '.timer-start' : '.stopwatch-start').disabled = false; update();
    } else if (button.matches('.stopwatch-reset, .timer-reset')) {
      stop(); widget.elapsed = 0; widget.remaining = Number(widget.dataset.duration);
      display.textContent = timer ? `${String(Math.floor(widget.remaining / 60)).padStart(2, '0')}:${String(widget.remaining % 60).padStart(2, '0')}` : '00:00:00'; widget.querySelectorAll('button').forEach((control) => { control.disabled = control.matches('.stopwatch-stop, .timer-pause'); });
      if (!timer) widget.querySelector('.stopwatch-laps').replaceChildren();
    } else if (button.matches('.stopwatch-lap')) {
      const lap = document.createElement('li'); lap.textContent = display.textContent; widget.querySelector('.stopwatch-laps').append(lap);
    }
  });
}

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
setupImagePreviews();
setupKeyboardShortcuts();
registerServiceWorker();
setupInstallPrompt();
setupNavigationOverflow();
setupSearchSuggestions();
setupCustomBangs();
setupCustomBangSearch();
setupSearchHistory();
setupInfiniteScroll();
setupVideoPreviews();
setupRelatedSearches();
setupHomepageWidgets();
setupBootRecovery();
setupManPageSearch(); setupChmodCalculator(); setupArchiveTimeline(); setupStopwatchTimers();
