// IDEA FEATURE: Video previews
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

if (document.querySelector('.video-results')) setupVideoPreviews();
