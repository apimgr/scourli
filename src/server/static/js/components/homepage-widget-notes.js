// IDEA FEATURE: Homepage widget notes
function openWidgetNotes(databaseName, create = true) {
  return new Promise((resolve, reject) => {
    const request = indexedDB.open(databaseName, 1);
    request.onupgradeneeded = () => {
      if (!create) {
        request.transaction.abort();
        return;
      }
      if (!request.result.objectStoreNames.contains('widgets')) request.result.createObjectStore('widgets');
    };
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => reject(request.error);
  });
}

function readWidgetNote(database) {
  const transaction = database.transaction('widgets', 'readonly');
  const request = transaction.objectStore('widgets').get('notes');
  return new Promise((resolve, reject) => {
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => reject(request.error);
  });
}

function writeWidgetNote(database, value) {
  const transaction = database.transaction('widgets', 'readwrite');
  transaction.objectStore('widgets').put(value, 'notes');
  return new Promise((resolve, reject) => {
    transaction.oncomplete = resolve;
    transaction.onerror = () => reject(transaction.error);
    transaction.onabort = () => reject(transaction.error);
  });
}

async function setupWidgetNotes(widget) {
  const textarea = widget.querySelector('[data-widget-notes]');
  if (!textarea) return false;
  const error = widget.querySelector('[data-notes-error]');
  try {
    const database = await openWidgetNotes('scourli-offline-data');
    let value;
    try {
      value = await readWidgetNote(database);
    } finally {
      database.close();
    }
    textarea.value = typeof value === 'string' ? value : '';
    textarea.hidden = false;
    let timer;
    textarea.addEventListener('input', () => {
      window.clearTimeout(timer);
      timer = window.setTimeout(async () => {
        try {
          const database = await openWidgetNotes('scourli-offline-data');
          try {
            await writeWidgetNote(database, textarea.value);
          } finally {
            database.close();
          }
        } catch {
          error.hidden = false;
        }
      }, 250);
    });
  } catch {
    textarea.value = '';
    textarea.hidden = false;
    error.hidden = false;
  }
  return true;
}
