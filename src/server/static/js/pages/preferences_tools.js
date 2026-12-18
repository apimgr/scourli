// IDEA FEATURE: OpenSearch URL preview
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
