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

async function readAndMigrateWidgetNote(database) {
  const value = await readWidgetNote(database);
  if (typeof value === 'string') return value;
  let legacyDatabase;
  try {
    legacyDatabase = await openWidgetNotes('search-offline-data', false);
    const legacy = await readWidgetNote(legacyDatabase);
    if (typeof legacy !== 'string') return undefined;
    await writeWidgetNote(database, legacy);
    return legacy;
  } catch {
    return undefined;
  } finally {
    legacyDatabase?.close();
  }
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
    const database = await openWidgetNotes('scourli-offline-data');
    let value;
    try {
      value = await readAndMigrateWidgetNote(database);
      if (typeof value !== 'string' && hasLegacyNotes) {
        await writeWidgetNote(database, legacyNotes);
      }
    } finally {
      database.close();
    }
    textarea.value = typeof value === 'string' ? value : legacyNotes;
    textarea.hidden = false;
    if (hasLegacyNotes) localStorage.removeItem('search_widget_notes');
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
    textarea.value = legacyNotes;
    textarea.hidden = false;
    error.hidden = false;
  }
  return true;
}
