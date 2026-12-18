// IDEA FEATURE: Search suggestions
function setupSearchSuggestions() {
  const input = document.querySelector('.search-input[list]');
  const list = input ? document.getElementById(input.getAttribute('list')) : null;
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

// IDEA FEATURE: Custom bangs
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

setupSearchSuggestions();
if (document.getElementById('custom-bangs-list')) setupCustomBangs();
if (document.querySelector('.search-form')) setupCustomBangSearch();
