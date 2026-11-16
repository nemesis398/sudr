// SPDX-License-Identifier: AGPL-3.0-or-later

// The script and the tape of a transcript are drawn by the browser from the
// answer of the engine (spec §4.5 and §4.6).
import { plainText, renderScript, renderTape } from './script.mjs';

// The clock in the bar shows the time in Berlin, the timezone the service
// keeps its times in (spec §4.2).
const clock = document.getElementById('clock');

if (clock) {
  const tick = () => {
    clock.textContent = new Intl.DateTimeFormat('de-DE', {
      timeZone: 'Europe/Berlin',
      hour: '2-digit',
      minute: '2-digit',
      hour12: false,
    }).format(new Date());
  };
  tick();
  setInterval(tick, 60000);
}

// The browser's part of the overview: the upload, the queue and the stream
// of changes (spec §4.4 and §5.3).
//
// Every write carries the token, and the sentences the browser writes itself
// come from the body, so that they are written in one place.
const body = document.body;
const token = document.querySelector('meta[name="sudr-token"]')?.content ?? '';
const uploading = body.dataset.uploading ?? '';
const lost = body.dataset.lost ?? '';
const unsure = body.dataset.unsure ?? '';
const copyFailed = body.dataset.copy ?? '';

// The space the reader looks at, and the page the reader is on.
const space = () => document.getElementById('space')?.value ?? 'own';
const page = () => body.dataset.page || 'overview';
// The query is what the reader searched for. The list of the transcripts
// page is the hits of the search, and the stream draws it.
const query = () => document.getElementById('search')?.value ?? '';
// The language the engine is to hear.
const language = () => document.getElementById('language')?.value ?? 'auto';

// The switch of the space draws the page of that space: it navigates to it.
document.getElementById('space')?.addEventListener('change', (e) => {
  e.target.form?.submit();
});

// The writes carry the space the reader is in: the answer is drawn in that
// view, and a household page that answered with the own queue would lose the
// rows of the others.
const spaceQuery = () => `?space=${encodeURIComponent(space())}`;

// The footer shows what the browser has to say and what the stream says. The
// browser's own words come first.
let ownText = '';
let serverText = '';

const paintFoot = () => {
  const foot = document.getElementById('foot');
  if (foot) foot.textContent = ownText || serverText;
};

// parse reads a piece of HTML into a fragment, so that the piece can be
// looked at before it is put in place.
const parse = (html) => {
  const t = document.createElement('template');
  t.innerHTML = html;
  return t.content;
};

// swap puts a piece of the page in place of the one it belongs to. The
// piece carries the id of the element it replaces.
const swap = (html) => {
  const el = parse(html).firstElementChild;
  if (!el || !el.id) return;
  const old = document.getElementById(el.id);
  if (!old) return;
  old.replaceWith(el);
  if (el.id === 'foot') {
    serverText = el.textContent.trim();
    ownText = '';
  }
  paintFoot();
};

// post sends a write to the service. The token goes with it, and the answer
// is a piece of the page that is put in place. A refusal is a sentence and
// goes into the footer.
//
// The promise it gives back says whether the write went through: false when
// the server refused it or when the answer never arrived. A caller that
// leaves the page waits for that, so that a refusal is read and not a page
// that is gone.
const post = (path, body) => {
  return fetch(path, {
    method: 'POST',
    headers: { 'X-Sudr-Token': token },
    body: body ?? null,
  })
    .then((res) => res.text().then((text) => ({ res, text })))
    .then(({ res, text }) => {
      if (res.ok) {
        swap(text);
        return true;
      }
      if (text.trimStart().startsWith('<')) {
        swap(text);
        return false;
      }
      ownText = text;
      paintFoot();
      return false;
    })
    .catch(() => {
      ownText = lost;
      paintFoot();
      return false;
    });
};

// The upload. XMLHttpRequest is used and not fetch, so that the progress of
// the file can be shown while it is on its way.
const upload = (file, mode) => {
  const form = new FormData();
  form.append('file', file);
  const xhr = new XMLHttpRequest();
  xhr.open('POST', `/jobs?mode=${mode}&language=${encodeURIComponent(language())}`);
  xhr.setRequestHeader('X-Sudr-Token', token);
  xhr.upload.onprogress = (e) => {
    if (!e.lengthComputable) return;
    const percent = Math.floor((e.loaded / e.total) * 100);
    // The placeholders are filled in one go: a name that holds "%d" must not
    // eat the number.
    ownText = uploading.replace(/%[sd]/g, (m) => (m === '%s' ? file.name : String(percent)));
    paintFoot();
  };
  xhr.onload = () => {
    ownText = '';
    if (xhr.status >= 200 && xhr.status < 300) {
      paintFoot();
      return;
    }
    ownText = xhr.responseText;
    paintFoot();
  };
  xhr.onerror = () => {
    ownText = lost;
    paintFoot();
  };
  xhr.send(form);
};

// The chooser of the file, and the mode a new recording goes into.
const chooser = document.getElementById('file');
let mode = 'queue';

if (chooser) {
  chooser.addEventListener('change', () => {
    const file = chooser.files?.[0];
    chooser.value = '';
    if (!file) return;
    upload(file, mode);
    mode = 'queue';
  });
}

document.getElementById('now')?.addEventListener('click', () => {
  mode = 'now';
  chooser?.click();
});

document.getElementById('add')?.addEventListener('click', () => {
  mode = 'queue';
  chooser?.click();
});

// The key "u" opens the chooser, when no field has the focus.
document.addEventListener('keydown', (e) => {
  if (e.key !== 'u' || e.metaKey || e.ctrlKey || e.altKey) return;
  const tag = document.activeElement?.tagName ?? '';
  if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') return;
  e.preventDefault();
  chooser?.click();
});

// The drop zone takes a file that is dropped on it.
const zone = document.getElementById('drop');

if (zone) {
  zone.addEventListener('dragover', (e) => {
    e.preventDefault();
    zone.classList.add('over');
  });
  zone.addEventListener('dragleave', () => zone.classList.remove('over'));
  zone.addEventListener('drop', (e) => {
    e.preventDefault();
    zone.classList.remove('over');
    const file = e.dataTransfer?.files?.[0];
    if (!file) return;
    upload(file, mode);
    mode = 'queue';
  });
}

// The buttons of a row. A button that carries a confirmation opens the
// dialog first.
document.addEventListener('click', (e) => {
  const button = e.target.closest?.('[data-act]');
  if (!button) return;
  const act = button.dataset.act;
  const id = button.dataset.job;
  if (button.dataset.confirm) {
    ask(button, () => post(`/jobs/${id}/${act}${spaceQuery()}`));
    return;
  }
  post(`/jobs/${id}/${act}${spaceQuery()}`);
});

// The dialog stands before a write that loses something.
const dialog = document.getElementById('dialog');
let pending = null;

const ask = (button, action) => {
  if (!dialog) {
    action();
    return;
  }
  pending = action;
  document.getElementById('dlg-title').textContent = button.dataset.confirmTitle ?? '';
  document.getElementById('dlg-text').textContent = button.dataset.confirm ?? '';
  document.getElementById('dlg-yes').textContent = button.textContent.trim();
  dialog.hidden = false;
};

document.getElementById('dlg-no')?.addEventListener('click', () => {
  if (dialog) dialog.hidden = true;
  pending = null;
});

document.getElementById('dlg-yes')?.addEventListener('click', () => {
  if (dialog) dialog.hidden = true;
  const action = pending;
  pending = null;
  if (action) action();
});

// The transcript page: the answer of the engine, the script and the tape
// drawn from it (spec §4.4 and §4.6).
//
// The server sends the answer as it is stored and the browser unpacks it, so
// that the server's part of the work is a file read and a copy.
const tr = document.getElementById('tr');
let answer = null;

if (tr?.dataset.src) {
  fetch(tr.dataset.src)
    .then((res) => (res.ok ? res.json() : null))
    .then((a) => {
      if (!a) return;
      answer = a;
      const tape = document.getElementById('tape');
      if (tape) tape.innerHTML = renderTape(a);
      const script = document.getElementById('script');
      if (script) script.innerHTML = renderScript(a, { unsure: unsure });
      // There is something to copy now, so the copy button comes out of
      // its hiding.
      const copy = document.getElementById('tr-copy');
      if (copy) copy.hidden = false;
      // A line of the transcript can be linked to: the search links to the
      // line a word is in.
      if (location.hash) {
        const line = document.getElementById(location.hash.slice(1));
        if (line) line.scrollIntoView();
      }
    })
    .catch(() => {
      ownText = lost;
      paintFoot();
    });
}

// The copy button puts the transcript on the clipboard, in the shape of the
// Markdown export. A clipboard that refuses the text says so in the footer.
document.getElementById('tr-copy')?.addEventListener('click', () => {
  if (!answer) return;
  navigator.clipboard.writeText(plainText(answer)).catch(() => {
    ownText = copyFailed;
    paintFoot();
  });
});

// The share of a transcript. The answer swaps the button, so the click is
// watched on the document and not on the button itself.
document.addEventListener('click', (e) => {
  const button = e.target.closest?.('[data-share]');
  if (!button) return;
  const shared = button.dataset.share === '1' ? '0' : '1';
  post(`/transcript/${button.dataset.id}/share`, new URLSearchParams({ shared: shared }));
});

// The delete of the transcript page. The recording is gone afterwards, so
// the reader goes back to the overview.
//
// The reader goes back only when the delete went through: a refusal (the
// recording is at the engine, or it is not there) is a sentence in the
// footer, and the recording is still there.
document.addEventListener('click', (e) => {
  const button = e.target.closest?.('[data-tr-delete]');
  if (!button) return;
  const id = button.dataset.trDelete;
  const run = () => post(`/jobs/${id}/delete${spaceQuery()}`).then((ok) => {
    if (!ok) return;
    location.href = '/' + spaceQuery();
  });
  if (button.dataset.confirm) {
    ask(button, run);
    return;
  }
  run();
});

// A row is dragged by its grip, and the drop writes the new order.
let dragged = null;

document.addEventListener('dragstart', (e) => {
  const grip = e.target.closest?.('.grip');
  dragged = grip?.closest('tr[data-job]') ?? null;
  if (!dragged) return;
  e.dataTransfer.effectAllowed = 'move';
  e.dataTransfer.setData('text/plain', dragged.dataset.job);
});

document.addEventListener('dragover', (e) => {
  if (!dragged) return;
  e.preventDefault();
  e.dataTransfer.dropEffect = 'move';
});

document.addEventListener('drop', (e) => {
  if (!dragged) return;
  e.preventDefault();
  const row = e.target.closest?.('tr[data-job]');
  const from = dragged.dataset.job;
  dragged = null;
  if (!row) return;
  const ids = [...document.querySelectorAll('#queue tr[data-job]')].map((tr) => tr.dataset.job);
  const at = ids.indexOf(from);
  const to = ids.indexOf(row.dataset.job);
  if (at < 0 || to < 0 || at === to) return;
  ids.splice(at, 1);
  ids.splice(to, 0, from);
  post(`/jobs/reorder${spaceQuery()}`, new URLSearchParams({ ids: ids.join(',') }));
});

// A drag that is given up leaves no row dragged: the next drag of anything
// must not reorder the queue.
document.addEventListener('dragend', () => {
  dragged = null;
});

// One stream per page: it puts the pieces of the page in place as they
// change.
let stream = null;

const openStream = () => {
  if (stream) return;
  stream = new EventSource(`/events?page=${page()}&space=${space()}&q=${encodeURIComponent(query())}`);
  for (const name of ['queue', 'recent', 'transcripts', 'need', 'foot']) {
    stream.addEventListener(name, (e) => swap(e.data));
  }
  stream.onerror = () => {
    ownText = lost;
    paintFoot();
  };
};

const closeStream = () => {
  if (!stream) return;
  stream.close();
  stream = null;
};

// A page that is not looked at does not need the stream.
document.addEventListener('visibilitychange', () => {
  if (document.hidden) closeStream();
  else openStream();
});

openStream();

// The forms of the vocabulary and of the settings page. Every write carries
// the token, the answer of the service goes into the footer, and the section
// of the page is drawn again, so that it shows what was saved.
//
// The listener is on the document, because a section that is drawn again
// brings new forms with it.
document.addEventListener('submit', (e) => {
  const form = e.target.closest?.('form[data-post]');
  if (!form) return;
  e.preventDefault();
  const button = form.querySelector('button[type=submit]');
  // A button that carries a confirmation opens the dialog first.
  if (button?.dataset.confirm) {
    ask(button, () => send(form));
    return;
  }
  send(form);
});

// send writes a form to the service and shows what the service said.
const send = async (form) => {
  const body = new URLSearchParams(new FormData(form));
  try {
    const res = await fetch(form.dataset.post, {
      method: 'POST',
      headers: { 'X-Sudr-Token': token },
      body,
    });
    const text = await res.text();
    ownText = text.trim();
    paintFoot();
    if (!res.ok) return;
    // The browser goes to another page: the sign-out ends the session,
    // and the danger zone takes the numbers of the person with it.
    if (form.dataset.go) {
      location.href = form.dataset.go;
      return;
    }
    await draw(form.dataset.page, form.closest('section')?.id);
  } catch {
    ownText = lost;
    paintFoot();
  }
};

// draw fetches a page again and puts its section in place of the old one, so
// that the page shows what the service has now.
const draw = async (page, id) => {
  if (!page || !id) return;
  const res = await fetch(page);
  const html = await res.text();
  const doc = parse(html);
  const fresh = doc.querySelector('#' + id);
  const old = document.getElementById(id);
  if (fresh && old) old.replaceWith(fresh);
  // The bar shows the name of the person, and a rename has to reach it.
  const name = doc.querySelector('.bar .space');
  const bar = document.querySelector('.bar .space');
  if (name && bar) bar.textContent = name.textContent;
};

// The password of a WebDAV place is an app password. Both texts are in the
// page, and the browser only shows the one that belongs to the kind that is
// chosen.
document.addEventListener('change', (e) => {
  if (e.target.id !== 'archive-kind') return;
  const app = e.target.value === 'webdav';
  const plain = document.getElementById('password-plain');
  const label = document.getElementById('password-app');
  if (plain) plain.hidden = app;
  if (label) label.hidden = !app;
});
