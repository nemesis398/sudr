// SPDX-License-Identifier: AGPL-3.0-or-later

// The script and the tape of a transcript are drawn by the browser from the
// engine's answer.
import { plainText, renderScript, renderTape, uploadMode, opensChooser, streamLost, drawRefusal, closesDialog, dialogWords } from './script.mjs';

// The clock in the bar shows the time in Berlin, the timezone the service
// keeps its times in.
const clock = document.getElementById('clock');

// The format of the clock is the same every minute, so it is made once.
const clockFormat = new Intl.DateTimeFormat('de-DE', {
  timeZone: 'Europe/Berlin',
  hour: '2-digit',
  minute: '2-digit',
  hour12: false,
});

if (clock) {
  const tick = () => {
    clock.textContent = clockFormat.format(new Date());
  };
  tick();
  setInterval(tick, 60000);
}

// The browser's part of the overview: the upload, the queue and the stream
// of changes.
//
// Every write carries the token.
const body = document.body;
const token = document.querySelector('meta[name="sudr-token"]')?.content ?? '';

// The sentences the browser writes itself.
const uploadingText = (name, percent) => `uploading ${name} · ${percent} %`;
const lostText = 'Lost the connection to súðr. Reload the page.';
const unsureText = 'The model was unsure of this word.';
const copyFailedText = 'The transcript could not be put on the clipboard.';

// The page the reader is on.
const page = () => body.dataset.page || 'overview';
// The query is what the reader searched for. The list of the transcripts
// page is the hits of the search, and the stream draws it.
const query = () => document.getElementById('search')?.value ?? '';
// The language the engine is to hear.
const language = () => document.getElementById('language')?.value ?? 'auto';

// The footer shows what the browser has to say and what the stream says. The
// browser's own words come first. Each says whether it is an error or a
// refusal, which the footer shows in red. The server's words start as the
// page drew them.
const firstFoot = document.getElementById('foot');
let ownText = '';
let ownBad = false;
let serverText = firstFoot?.textContent.trim() ?? '';
let serverBad = firstFoot?.classList.contains('bad') ?? false;

const paintFoot = () => {
  const foot = document.getElementById('foot');
  if (!foot) return;
  foot.textContent = ownText || serverText;
  foot.classList.toggle('bad', ownText ? ownBad : serverBad);
};

// own writes the sentence the browser says itself into the foot. bad marks
// an error or a refusal.
const own = (text, bad = false) => {
  ownText = text;
  ownBad = bad;
  paintFoot();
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
    serverBad = el.classList.contains('bad');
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
const post = async (path, payload) => {
  try {
    const res = await fetch(path, {
      method: 'POST',
      headers: { 'X-Sudr-Token': token },
      body: payload ?? null,
    });
    const text = await res.text();
    if (res.ok) {
      swap(text);
      return true;
    }
    if (text.trimStart().startsWith('<')) {
      swap(text);
      return false;
    }
    own(text, true);
    return false;
  } catch {
    own(lostText, true);
    return false;
  }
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
    own(uploadingText(file.name, percent));
  };
  xhr.onload = () => {
    if (xhr.status >= 200 && xhr.status < 300) {
      own('');
      return;
    }
    own(xhr.responseText, true);
  };
  xhr.onerror = () => {
    own(lostText, true);
  };
  xhr.send(form);
};

// The chooser of the file, and the mode a new recording goes into.
const chooser = document.getElementById('file');
const mode = uploadMode();

if (chooser) {
  chooser.addEventListener('change', () => {
    const file = chooser.files?.[0];
    chooser.value = '';
    if (!file) return;
    upload(file, mode.take());
  });
  // A chooser that is cancelled leaves the mode it was opened with behind.
  chooser.addEventListener('cancel', () => {
    mode.cancel();
  });
}

document.getElementById('now')?.addEventListener('click', () => {
  mode.choose('now');
  chooser?.click();
});

document.getElementById('add')?.addEventListener('click', () => {
  mode.choose('queue');
  chooser?.click();
});

// The key "u" opens the chooser, when no field has the focus and the dialog
// is not open.
document.addEventListener('keydown', (e) => {
  const tag = document.activeElement?.tagName ?? '';
  const dialogOpen = document.getElementById('dialog')?.hidden === false;
  if (!opensChooser(e, tag, dialogOpen)) return;
  e.preventDefault();
  mode.choose('queue');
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
    // A drop is always for the queue, whatever a cancelled chooser left.
    mode.cancel();
    upload(file, 'queue');
  });
}

// The buttons of a row. A button that carries a confirmation opens the
// dialog first.
document.addEventListener('click', (e) => {
  const button = e.target.closest?.('[data-act]');
  if (!button) return;
  const act = button.dataset.act;
  const id = button.dataset.job;
  confirmOr(button, () => post(`/jobs/${id}/${act}`));
});

// The dialog stands before a write that loses something.
const dialog = document.getElementById('dialog');
let pending = null;

// The button the dialog was opened from, so that closing it gives the focus
// back. The write can swap the button, so only a button that is still in the
// page gets it.
let opener = null;

const ask = (button, action) => {
  if (!dialog) {
    action();
    return;
  }
  pending = action;
  opener = button;
  const words = dialogWords(button.dataset, button.textContent);
  document.getElementById('dlg-title').textContent = words.title;
  document.getElementById('dlg-text').textContent = words.text;
  document.getElementById('dlg-yes').textContent = words.yes;
  dialog.hidden = false;
  // The safe button has the focus, so that Enter keeps things as they are.
  document.getElementById('dlg-no')?.focus();
};

// confirmOr opens the dialog when the button carries a confirmation, and
// does the thing when it does not.
const confirmOr = (button, action) => {
  if (button?.dataset.confirm) {
    ask(button, action);
    return;
  }
  action();
};

// closeDialog hides the dialog and forgets what it was going to do.
const closeDialog = () => {
  if (dialog) dialog.hidden = true;
  pending = null;
  if (opener?.isConnected) opener.focus();
  opener = null;
};

// Escape gives the dialog up, the same as the button that keeps things.
document.addEventListener('keydown', (e) => {
  if (!closesDialog(e, dialog?.hidden === false)) return;
  e.preventDefault();
  closeDialog();
});

document.getElementById('dlg-no')?.addEventListener('click', () => {
  closeDialog();
});

document.getElementById('dlg-yes')?.addEventListener('click', () => {
  const action = pending;
  closeDialog();
  if (action) action();
});

// The transcript page: the engine's answer, the script and the tape
// drawn from it.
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
      if (script) script.innerHTML = renderScript(a, { unsure: unsureText });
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
      own(lostText, true);
    });
}

// The copy button puts the transcript on the clipboard, in the shape of the
// Markdown export. A clipboard that refuses the text says so in the footer.
document.getElementById('tr-copy')?.addEventListener('click', () => {
  if (!answer) return;
  navigator.clipboard.writeText(plainText(answer)).catch(() => {
    own(copyFailedText, true);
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
  const run = () => post(`/jobs/${id}/delete`).then((ok) => {
    if (!ok) return;
    location.href = '/';
  });
  confirmOr(button, run);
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
  post('/jobs/reorder', new URLSearchParams({ ids: ids.join(',') }));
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
  stream = new EventSource(`/events?page=${page()}&q=${encodeURIComponent(query())}`);
  for (const name of ['queue', 'recent', 'transcripts', 'need', 'foot']) {
    stream.addEventListener(name, (e) => swap(e.data));
  }
  // The browser reconnects by itself after an error, so only a stream that
  // is closed is lost.
  stream.onerror = (e) => {
    if (streamLost(e.target.readyState)) own(lostText, true);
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
  confirmOr(button, () => send(form));
});

// send writes a form to the service and shows what the service said.
const send = async (form) => {
  const params = new URLSearchParams(new FormData(form));
  try {
    const res = await fetch(form.dataset.post, {
      method: 'POST',
      headers: { 'X-Sudr-Token': token },
      body: params,
    });
    const text = await res.text();
    own(text.trim(), !res.ok);
    if (!res.ok) return;
    // The browser goes to another page: the sign-out ends the session,
    // and the danger zone takes the numbers of the person with it.
    if (form.dataset.go) {
      location.href = form.dataset.go;
      return;
    }
    await draw(form.dataset.page, form.closest('section')?.id);
  } catch {
    own(lostText, true);
  }
};

// draw fetches a page again and puts its section in place of the old one, so
// that the page shows what the service has now.
const draw = async (page, id) => {
  if (!page || !id) return;
  const res = await fetch(page);
  const refusal = drawRefusal(res);
  if (refusal) {
    own(refusal, true);
    return;
  }
  const html = await res.text();
  const doc = parse(html);
  const fresh = doc.querySelector('#' + id);
  const old = document.getElementById(id);
  if (fresh && old) old.replaceWith(fresh);
  // The bar shows the name of the person, and a rename has to reach it.
  const drawn = doc.querySelector('.bar .space');
  const bar = document.querySelector('.bar .space');
  if (drawn && bar) bar.textContent = drawn.textContent;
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
