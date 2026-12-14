# 🎙️ What súðr does

- **Overview:** drop a file on the page or press `u`, and it goes into the
  queue of the person who is signed in. The queue shows what waits, what is at
  the engine and what is finished, and it updates itself over Server-Sent
  Events while the page is open.
- **Queue:** ten recordings may wait for the engine at a time. A recording can
  be paused, moved up and down the queue and canceled, and a canceled
  recording is deleted with its file.
- **Transcripts:** every recording keeps its transcript, and the page of one
  shows the tape of the recording and its script with the times. The words are
  drawn by the browser, so a long transcript costs the server nothing but a
  file.
- **Search:** the transcripts are indexed per segment, so a word is found in
  the text of a recording and in its name. The text folds the umlauts, so `Muller`
  finds `Müller`.
- **Vocabulary:** every person has a file of words the engine should hear, and
  the terms are sent with the recording. The file has a budget of 32 estimated
  tokens, and the page says how many words were left out of it.
- **Exports:** a transcript is downloaded as JSON, as Markdown or as a PDF,
  with the times in the accent of the house.
- **Archive:** a recording whose transcript is saved is moved to the SMB or
  WebDAV folder of its owner, or deleted when there is no archive.
- **Profile:** every person has a page of their own: the name the interface
  shows, the numbers of their recordings, their archive, their password, and
  the sign-out.
- **Household:** the accounts of the house are a list, and the transcripts
  that others share are among the reader's own.
- **Admin panel:** an admin sees the accounts, the state of the service, and
  the jobs that need a person.

Nobody sees the recordings of somebody else. A transcript reaches the household
only when its owner shares it, and then read-only.
