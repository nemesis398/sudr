// SPDX-License-Identifier: AGPL-3.0-or-later

// The tests of the browser's part: the script and the tape. The functions
// are pure, so they are tested without a DOM.

import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

import {
  THRESHOLD,
  GAP,
  centiseconds,
  formatTime,
  joinWords,
  tapeBlocks,
  plainText,
  escapeHTML,
  renderScript,
  renderTape,
  uploadMode,
  opensChooser,
  streamLost,
  drawRefusal,
  loadAnswer,
  closesDialog,
  dialogWords,
  sectionsToDraw,
  REFUSED,
  uploadingText,
  lostText,
  unsureText,
  copyFailedText,
} from './script.mjs';

const answer = JSON.parse(
  readFileSync(new URL('../../testdata/answer.json', import.meta.url), 'utf8'),
);

// oneHour is the shape the budget is measured on: a one-hour recording, 900
// segments of 10 words, every word in two tokens.
function oneHour() {
  const segments = [];
  for (let i = 0; i < 900; i++) {
    const words = [];
    for (let w = 0; w < 10; w++) {
      words.push({ word: ' word' + w, probability: 0.98 });
      words.push({ word: 'more' + w, probability: 0.97 });
    }
    segments.push({ start: i * 4, end: i * 4 + 3.5, words });
  }
  return { language: 'german', duration: 3600, text: '', segments };
}

test('the two constants', () => {
  assert.equal(THRESHOLD, 0.6);
  assert.equal(GAP, 0.3);
});

// unsureWords gives the texts of the words a drawing marks as unsure.
function unsureWords(html) {
  return [...html.matchAll(/<span class="unsure"[^>]*>([^<]*)<\/span>/g)].map((m) => m[1]);
}

// The times of the script: mm:ss.dd under an hour, h:mm:ss.dd from an hour on.
// A time below zero is shown as zero, the way the Go side shows it.
test('formatTime', () => {
  assert.equal(formatTime(0), '00:00.00');
  assert.equal(formatTime(4.12), '00:04.12');
  assert.equal(formatTime(59.999), '01:00.00');
  assert.equal(formatTime(3599.99), '59:59.99');
  assert.equal(formatTime(3600), '1:00:00.00');
  assert.equal(formatTime(3725.5), '1:02:05.50');
  assert.equal(formatTime(10800.5), '3:00:00.50');
  assert.equal(formatTime(-0.5), '00:00.00');
  assert.equal(formatTime(-1), '00:00.00');
  assert.equal(formatTime(-3600), '00:00.00');
});

// The hundredths of a second that name a line of a transcript. The Go side
// rounds the same way, so that the link of a hit finds the line. A time below
// zero is zero, so a broken answer does not put a minus into the id.
test('centiseconds', () => {
  assert.equal(centiseconds(0), 0);
  assert.equal(centiseconds(4.12), 412);
  assert.equal(centiseconds(12.5), 1250);
  assert.equal(centiseconds(59.999), 6000);
  assert.equal(centiseconds(-0.5), 0);
  assert.equal(centiseconds(-1), 0);
});

// The words list of the engine holds tokens, not words. A token that starts
// with a space begins a word, the others continue it, and the word takes the
// lowest probability of its pieces.
test('joinWords', () => {
  const words = joinWords(answer.segments[1]);
  assert.equal(words.length, 4);
  assert.deepEqual(
    words.map((w) => w.text),
    [' Wir', ' prüfen', ' die', ' Selbstwirksamkeitserwartung.'],
  );
  assert.deepEqual(
    words.map((w) => w.p),
    [0.98, 0.95, 0.99, 0.42],
  );
  assert.deepEqual(joinWords(answer.segments[0]), []);
});

// The tape draws segments that touch or are less than 0.3 s apart as one
// block: the engine cuts its segments at about 60 characters, and those cuts
// are not pauses.
test('tapeBlocks', () => {
  assert.deepEqual(tapeBlocks(answer.segments), [
    { start: 0, end: 4 },
    { start: 5, end: 11 },
    { start: 3725.5, end: 3728 },
  ]);
});

test('renderScript', () => {
  const html = renderScript(answer, { unsure: 'U' });

  // Every row carries its own id and its own time, in the order of the
  // segments.
  const rows = [...html.matchAll(/<div class="line" id="t-(\d+)">(.*?)<\/div>/g)];
  assert.equal(rows.length, 4);
  assert.deepEqual(
    rows.map((m) => m[1]),
    ['0', '500', '840', '372550'],
  );
  assert.deepEqual(
    rows.map((m) => /<span class="time">([^<]*)<\/span>/.exec(m[2])[1]),
    ['00:00.00', '00:05.00', '00:08.40', '1:02:05.50'],
  );

  const unsure = html.match(/<span class="unsure"[^>]*>/g) ?? [];
  assert.equal(unsure.length, 1);
  assert.ok(unsure[0].includes('title="U"'));
  assert.ok(
    html.includes('<span class="unsure" title="U">Selbstwirksamkeitserwartung.</span>'),
    'the unsure word is not marked around its text',
  );

  // A row drawn from tokens begins in the same column as a row drawn from a
  // text, and the copy button carries the same text as the row.
  assert.ok(
    !html.includes('<span class="text"> '),
    'a row begins with a space',
  );

  // The text of the engine is text, not markup.
  assert.ok(html.includes('Und &lt;b&gt;das&lt;/b&gt; ist alles.'));
  assert.ok(!html.includes('<b>'), 'the script holds a tag of the engine');
});

// A word below the threshold is marked and no other: a word of 0.6 is not
// below 0.6, and the threshold can be given by the caller.
test('the threshold of the unsure words', () => {
  const two = {
    segments: [
      {
        start: 0,
        end: 1,
        text: ' sicher unsicher',
        words: [
          { word: ' sicher', probability: 0.6 },
          { word: ' unsicher', probability: 0.59 },
        ],
      },
    ],
  };

  assert.deepEqual(unsureWords(renderScript(two, { unsure: 'U' })), ['unsicher']);
  assert.deepEqual(unsureWords(renderScript(two, { threshold: 0.8, unsure: 'U' })), [
    'sicher',
    'unsicher',
  ]);
});

test('renderTape', () => {
  const svg = renderTape(answer);
  assert.ok(
    svg.startsWith('<svg viewBox="0 0 3730 1" preserveAspectRatio="none">'),
    `the tape does not start with its box: ${svg.slice(0, 80)}`,
  );
  assert.equal((svg.match(/<rect class="silence"[^>]*>/g) ?? []).length, 1);
  const speech = svg.match(/<rect class="speech"[^>]*>/g) ?? [];
  assert.equal(speech.length, 3);
  assert.ok(svg.includes('<rect class="speech" x="0" y="0" width="4" height="1">'));
  assert.ok(svg.includes('<rect class="speech" x="5" y="0" width="6" height="1">'));
  assert.ok(svg.includes('<rect class="speech" x="3725.5" y="0" width="2.5" height="1">'));
});

// The plain text is what the copy button puts on the clipboard, and it is
// the body of the Markdown export.
test('plainText', () => {
  assert.equal(
    plainText(answer),
    [
      '[00:00.00] Guten Tag, das ist ein Test für die Oberfläche.',
      '[00:05.00] Wir prüfen die Selbstwirksamkeitserwartung.',
      '[00:08.40] Und <b>das</b> ist alles.',
      '[1:02:05.50] Nach einer Stunde.',
    ].join('\n'),
  );
});

test('escapeHTML', () => {
  assert.equal(
    escapeHTML('<a href="x">&\''),
    '&lt;a href=&quot;x&quot;&gt;&amp;&#39;',
  );
});

// The budget of the browser's part: the script and the tape of a one-hour
// recording in under 100 ms.
test('the drawing of a one-hour transcript', () => {
  const big = oneHour();
  const runs = [];
  for (let i = 0; i < 5; i++) {
    const start = performance.now();
    renderScript(big, { unsure: 'U' });
    renderTape(big);
    runs.push(performance.now() - start);
  }
  runs.sort((a, b) => a - b);
  const median = runs[Math.floor(runs.length / 2)];
  assert.ok(
    median < 100,
    `the median of 5 runs is ${median.toFixed(1)} ms, the budget is 100 ms`,
  );
});

// The mode of an upload belongs to one choice of a file. A chooser that is
// cancelled fires no change, so the mode has to go back on its own, or the
// next recording goes to the engine instead of into the queue.
test('the mode resets when the chooser is cancelled', () => {
  const mode = uploadMode();
  assert.equal(mode.take(), 'queue');
  mode.choose('now');
  mode.cancel();
  assert.equal(mode.take(), 'queue');
  mode.choose('now');
  assert.equal(mode.take(), 'now');
  assert.equal(mode.take(), 'queue');
});

test('u does nothing while the dialog is open', () => {
  const plain = { key: 'u', metaKey: false, ctrlKey: false, altKey: false };
  assert.equal(opensChooser(plain, 'BODY', false), true);
  assert.equal(opensChooser(plain, 'BODY', true), false);
  assert.equal(opensChooser(plain, 'INPUT', false), false);
  assert.equal(opensChooser({ ...plain, ctrlKey: true }, 'BODY', false), false);
  assert.equal(opensChooser({ ...plain, key: 'x' }, 'BODY', false), false);
});

test('copy and markdown take the same text', () => {
  // The tokens say something else than the text. The Markdown export takes
  // the text of the segment, so the copy does too.
  const odd = {
    segments: [
      {
        start: 1,
        end: 2,
        text: ' The text of the segment.',
        words: [
          { word: ' Other', probability: 0.9 },
          { word: ' words', probability: 0.9 },
        ],
      },
    ],
  };
  assert.equal(plainText(odd), '[00:01.00] The text of the segment.');
});

// An EventSource reconnects by itself after an error. Only a closed stream
// is lost.
test('lost shows only when the stream is closed', () => {
  assert.equal(streamLost(0), false); // CONNECTING: the browser is trying again
  assert.equal(streamLost(1), false); // OPEN
  assert.equal(streamLost(2), true); // CLOSED
});

test('draw shows a refusal', () => {
  const sentence = drawRefusal({ ok: false, status: 500 });
  assert.match(sentence, /^[A-Z].*\.$/);
  assert.equal(drawRefusal({ ok: false, status: 403 }), sentence);
  assert.equal(drawRefusal({ ok: true, status: 200 }), '');
});

// The transcript page fetches the engine's answer. A refused fetch, such as
// a session that ended, says so in the footer instead of leaving the script
// empty without a word.
test('the transcript page shows a refusal', async () => {
  const refused = await loadAnswer({ ok: false, status: 401, json: () => assert.fail('read a refusal') });
  assert.deepEqual(refused, { answer: null, refusal: REFUSED });
  const a = { segments: [] };
  assert.deepEqual(await loadAnswer({ ok: true, status: 200, json: async () => a }), { answer: a, refusal: '' });
});

test('escape closes the dialog', () => {
  assert.equal(closesDialog({ key: 'Escape' }, true), true);
  // Nothing is open, so Escape is left to the page.
  assert.equal(closesDialog({ key: 'Escape' }, false), false);
  assert.equal(closesDialog({ key: 'Enter' }, true), false);
  assert.equal(closesDialog({ key: 'u' }, true), false);
});

test('the dialog names what it confirms', () => {
  const data = {
    confirmTitle: 'Cancel the transcription?',
    confirm: 'The engine stops and the recording is deleted.',
    confirmLabel: 'Cancel transcription',
  };
  assert.deepEqual(dialogWords(data, ' cancel '), {
    title: 'Cancel the transcription?',
    text: 'The engine stops and the recording is deleted.',
    yes: 'Cancel transcription',
  });
  // A button without a label gives its own text.
  const bare = { confirmTitle: 'Delete this recording?', confirm: 'Its transcript goes with it.' };
  assert.equal(dialogWords(bare, ' delete ').yes, 'delete');
});

// The browser's own sentences are pinned in full: a lost stream and a
// refused refresh are what a reader sees when the page cannot help itself.
test('the browser says its own sentences', () => {
  assert.equal(lostText, 'Lost the connection to súðr. Reload the page.');
  assert.equal(REFUSED, 'The page could not be refreshed.');
  assert.equal(drawRefusal({ ok: false, status: 502 }), REFUSED);
  assert.equal(unsureText, 'The model was unsure of this word.');
  assert.equal(copyFailedText, 'The transcript could not be put on the clipboard.');
  // Errors and refusals are sentences, and a status line is lowercase.
  for (const sentence of [lostText, REFUSED, unsureText, copyFailedText]) {
    assert.match(sentence, /^[A-Z].*\.$/);
  }
  assert.equal(uploadingText('memo.m4a', 42), 'uploading memo.m4a · 42 %');
});

// A form draws its own section again, and the sections it names in
// data-also, because a new account changes the lists beside its form.
test('a form draws the sections it changes', () => {
  assert.deepEqual(sectionsToDraw('admin-new', 'admin-accounts admin-password'), ['admin-new', 'admin-accounts', 'admin-password']);
  assert.deepEqual(sectionsToDraw('vocabulary', undefined), ['vocabulary']);
  assert.deepEqual(sectionsToDraw('profile-name', '  '), ['profile-name']);
  // A form outside a section still draws the ones it names.
  assert.deepEqual(sectionsToDraw(undefined, 'admin-accounts'), ['admin-accounts']);
});
