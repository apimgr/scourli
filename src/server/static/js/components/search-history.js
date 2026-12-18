// IDEA FEATURE: Search history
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

if (document.querySelector('[data-js-search-history-section], [data-search-results]')) setupSearchHistory();
