// IDEA FEATURE: Homepage widgets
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
    if (widget.dataset.serverRendered === 'true') return;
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

if (document.getElementById('widget-grid')) setupHomepageWidgets();
