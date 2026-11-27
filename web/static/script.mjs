// SPDX-License-Identifier: AGPL-3.0-or-later

// The browser's part of a transcript: the script and the tape. The functions
// here are pure, so the tests call them without a DOM, and the page puts the
// strings they return in with innerHTML.

// THRESHOLD is the probability under which a word is marked as unsure. It is
// a constant, not a setting.
export const THRESHOLD = 0.6;

// GAP is the silence under which two segments are drawn as one block on the
// tape. The engine cuts its segments at about 60 characters, and
// those cuts are not pauses.
export const GAP = 0.3;

// escapeHTML makes a text safe to put in a page. The order matters: the
// ampersand goes first, or the escapes of the other characters are escaped
// again.
export function escapeHTML(s) {
  return String(s)
    .replaceAll('&', '&amp;')
    .replaceAll('<', '&lt;')
    .replaceAll('>', '&gt;')
    .replaceAll('"', '&quot;')
    .replaceAll("'", '&#39;');
}

// centiseconds are the hundredths of a second that name a line of a
// transcript. The seconds are rounded to whole hundredths, so the last two
// digits do not flicker between two values. The Go side rounds the same way,
// so both have to be changed together.
//
// A time below zero is zero, so a broken answer does not put a minus into
// the id of a line.
export function centiseconds(seconds) {
  const s = seconds < 0 ? 0 : seconds;
  return Math.round(s * 100);
}

// formatTime formats seconds the way the script of a transcript is timed:
// mm:ss.dd under an hour, h:mm:ss.dd from an hour on. The seconds are
// rounded to whole hundredths first, so the last two digits do not flicker
// between two values. The Go side formats the same way, so both have to be
// changed together.
export function formatTime(seconds) {
  const cs = centiseconds(seconds);
  if (cs < 360000) {
    return `${pad(cs / 6000)}:${pad((cs / 100) % 60)}.${pad(cs % 100)}`;
  }
  return `${Math.floor(cs / 360000)}:${pad((cs / 6000) % 60)}:${pad((cs / 100) % 60)}.${pad(cs % 100)}`;
}

// joinWords joins the tokens of a segment into words. The words list of the
// engine holds tokens, not words: a token that starts with a space begins a
// word, the others continue the current one, and the word takes the lowest
// probability of its pieces.
export function joinWords(segment) {
  const words = [];
  for (const token of segment.words ?? []) {
    const text = token.word ?? '';
    const p = token.probability ?? 1;
    if (words.length === 0 || text.startsWith(' ')) {
      words.push({ text, p });
      continue;
    }
    const word = words[words.length - 1];
    word.text += text;
    if (p < word.p) word.p = p;
  }
  return words;
}

// tapeBlocks gives the stretches of speech on the tape. Segments that touch
// or are less than 0.3 s apart are one block.
export function tapeBlocks(segments) {
  const blocks = [];
  for (const seg of segments ?? []) {
    const last = blocks[blocks.length - 1];
    if (last && seg.start - last.end < GAP) {
      if (seg.end > last.end) last.end = seg.end;
      continue;
    }
    blocks.push({ start: seg.start, end: seg.end });
  }
  return blocks;
}

// renderScript draws the transcript as a script: a row per segment, with the
// time in the left column and the text in the right one. A word below the
// threshold is marked, with the title the page passes in.
export function renderScript(answer, opts = {}) {
  const threshold = opts.threshold ?? THRESHOLD;
  const unsure = opts.unsure ?? '';
  const parts = [];
  for (const seg of answer.segments ?? []) {
    parts.push(`<div class="line" id="t-${centiseconds(seg.start)}">`);
    parts.push(`<span class="time">${formatTime(seg.start)}</span>`);
    parts.push(`<span class="text">${lineText(seg, threshold, unsure)}</span>`);
    parts.push('</div>');
  }
  return parts.join('');
}

// renderTape draws the tape: the silences in one background and the speech
// in blocks over it, each as wide as the stretch is long relative to the
// whole recording.
export function renderTape(answer) {
  const blocks = tapeBlocks(answer.segments ?? []);
  const end = blocks.length > 0 ? blocks[blocks.length - 1].end : 0;
  const width = Math.max(answer.duration ?? 0, end);
  const w = num(width);
  const parts = [`<svg viewBox="0 0 ${w} 1" preserveAspectRatio="none">`];
  parts.push(`<rect class="silence" x="0" y="0" width="${w}" height="1"></rect>`);
  for (const block of blocks) {
    parts.push(
      `<rect class="speech" x="${num(block.start)}" y="0" width="${num(block.end - block.start)}" height="1"></rect>`,
    );
  }
  parts.push('</svg>');
  return parts.join('');
}

// uploadMode holds the mode a new recording goes into: "queue" or "now". A
// mode belongs to one choice of a file. A chooser that is cancelled fires no
// change, so the page calls cancel then, and take hands the mode over and
// puts it back, so that a recording that goes to the engine directly does not
// make the next one do the same.
export function uploadMode() {
  let mode = 'queue';
  return {
    choose(m) {
      mode = m;
    },
    cancel() {
      mode = 'queue';
    },
    take() {
      const m = mode;
      mode = 'queue';
      return m;
    },
  };
}

// opensChooser says whether a key press opens the file chooser: the key "u"
// without a modifier, while no field has the focus and the confirmation
// dialog is not open (a key behind the dialog must not start an upload).
export function opensChooser(e, tag, dialogOpen) {
  if (e.key !== 'u' || e.metaKey || e.ctrlKey || e.altKey) return false;
  if (dialogOpen) return false;
  return !(tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT');
}

// closesDialog says whether a key press closes the confirmation dialog:
// Escape, while the dialog is open. It is the same as pressing the button
// that keeps things as they are.
export function closesDialog(e, dialogOpen) {
  return dialogOpen && e.key === 'Escape';
}

// dialogWords gives the words of the confirmation dialog for a button: the
// title, the sentence and the label of the button that confirms. The label
// names what is confirmed ("Cancel transcription"), so the dialog does not
// repeat the small word on the button that opened it. A button without a
// label gives its own text.
export function dialogWords(data, buttonText) {
  return {
    title: data.confirmTitle ?? '',
    text: data.confirm ?? '',
    yes: data.confirmLabel || (buttonText ?? '').trim(),
  };
}

// sectionsToDraw names the sections a form's answer draws again: the form's
// own, and the ones it lists in data-also, separated by spaces. A new account
// changes the lists beside its form, so that form names them.
export function sectionsToDraw(own, also) {
  const named = (also ?? '').split(/\s+/).filter(Boolean);
  return own ? [own, ...named] : named;
}

// CLOSED is the readyState of an EventSource that has given up.
const CLOSED = 2;

// streamLost says whether the stream is lost. An EventSource that has an
// error reconnects by itself and stays CONNECTING meanwhile, so only a
// closed one is lost and worth a sentence.
export function streamLost(readyState) {
  return readyState === CLOSED;
}

// The sentences the browser writes itself. They live here, beside REFUSED,
// so that a test can pin them: the page's own tests cannot reach the script
// that draws the page.
export const uploadingText = (name, percent) => `uploading ${name} · ${percent} %`;
export const lostText = 'Lost the connection to súðr. Reload the page.';
export const unsureText = 'The model was unsure of this word.';
export const copyFailedText = 'The transcript could not be put on the clipboard.';

// REFUSED is what the page says when a page it fetches again is refused.
export const REFUSED = 'The page could not be refreshed.';

// drawRefusal gives the sentence for an answer of the service that is not
// ok, and an empty text for one that is.
export function drawRefusal(res) {
  return res.ok ? '' : REFUSED;
}

// loadAnswer reads the engine's answer from the response of the transcript
// page's fetch. A response that is not ok gives no answer and the sentence
// of drawRefusal, so that the page says why the script stays empty.
export async function loadAnswer(res) {
  const refusal = drawRefusal(res);
  if (refusal) return { answer: null, refusal };
  return { answer: await res.json(), refusal: '' };
}

// plainText gives the transcript as text, one line per segment: the time in
// brackets and the text, in the shape of the Markdown export. It is what the
// copy button puts on the clipboard. The text is the text of the segment and
// not the tokens, because the export takes the text of the segment, and a
// copy has to equal it.
export function plainText(answer) {
  const lines = [];
  for (const seg of answer.segments ?? []) {
    lines.push(`[${formatTime(seg.start)}] ${(seg.text ?? '').trim()}`);
  }
  return lines.join('\n');
}

// segmentWords gives the words of a segment with their probabilities. A
// segment with tokens is drawn from them, so its unsure words can be marked;
// a segment without tokens is drawn from its text, as one word that is not
// unsure. The first word carries no space in front of it, so a row drawn
// from tokens begins in the same column as a row drawn from a text.
function segmentWords(seg) {
  const words = joinWords(seg);
  if (words.length === 0) {
    return [{ text: (seg.text ?? '').trim(), p: 1 }];
  }
  const [first, ...rest] = words;
  return [{ text: first.text.replace(/^\s+/, ''), p: first.p }, ...rest];
}

// lineText gives the text of one row, with the unsure words marked.
function lineText(seg, threshold, unsure) {
  const words = segmentWords(seg);
  const title = unsure ? ` title="${escapeHTML(unsure)}"` : '';
  let out = '';
  for (const word of words) {
    const space = word.text.startsWith(' ') ? ' ' : '';
    const rest = word.text.slice(space.length);
    out += space;
    if (word.p < threshold) {
      out += `<span class="unsure"${title}>${escapeHTML(rest)}</span>`;
    } else {
      out += escapeHTML(rest);
    }
  }
  return out;
}

// pad gives a number two digits, so the minutes and the seconds of a time
// line up in their column.
function pad(n) {
  return String(Math.floor(n)).padStart(2, '0');
}

// num gives a number for an attribute of the tape: three decimals are more
// than a pixel of it holds, and the trailing zeros are noise.
function num(n) {
  return String(Math.round(n * 1000) / 1000);
}
