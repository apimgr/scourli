// IDEA FEATURE: Image preview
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

if (document.getElementById('image-preview-dialog')) setupImagePreviews();
