// IDEA FEATURE: Live word statistics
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
// IDEA FEATURE: Manual page search
function setupManPageSearch() {
  document.querySelectorAll('[data-man-search]').forEach((input) => input.addEventListener('input', () => document.querySelectorAll('.man-section').forEach((section) => {
    const match = !input.value.trim() || section.textContent.toLocaleLowerCase().includes(input.value.trim().toLocaleLowerCase());
    section.hidden = !match; if (section.matches('details') && match) section.open = true;
  })));
}
// IDEA FEATURE: Chmod permission grid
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
// IDEA FEATURE: Stopwatch and timers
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
setupManPageSearch();
setupChmodCalculator();
if (document.querySelector('.stopwatch-widget, .timer-widget')) setupStopwatchTimers();
