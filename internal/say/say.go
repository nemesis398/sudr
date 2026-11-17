// SPDX-License-Identifier: AGPL-3.0-or-later

// Package say holds every sentence the interface shows (spec §4.9).
// Change wording here and nowhere else.
package say

const (
	TabOverview, TabTranscripts, TabVocabulary = "Overview", "Transcripts", "Vocabulary"
	SpaceHousehold                             = "the household"
	SearchPlaceholder                          = "search transcripts"

	SecDrop        = "drop a file to transcribe"
	SecDropHint    = "or press u to choose one"
	SecNow         = "transcribe now"
	SecAddQueue    = "add to the queue"
	SecQueue       = "queue · %d jobs"
	SecQueueEmpty  = "nothing is waiting · drop a file above to transcribe it"
	SecRecentEmpty = "no transcript yet"
	SecNoHits      = "nothing found"
	SecRecent      = "last transcripts"
	SecTranscripts = "transcripts · %d"
	SecVocabulary  = "vocabulary · %d words"
	SecArchive     = "your archive"
	Counter        = "%d queued · %d running"
	OthersWaiting  = "%s · %d waiting"

	// The line under the name of a recording (spec §4.4).
	//
	// The factor and the word are apart, because the factor gets a fixed
	// width and the word follows it, so that the word does not move when
	// the factor changes (spec §4.3).
	Realtime     = "%.1fx"
	RealtimeWord = "realtime"
	Words        = "%d words"

	FootEngineOK   = "the engine answers · %d of %d workers busy"
	FootEngineDown = "the engine at %s does not answer: %s · trying again at %s"
	FootLost       = "lost the connection to súðr · reconnecting"
	FootUploading  = "uploading %s · %d %%"
	FootVocabSaved = "saved the vocabulary · %d words"
	FootLeftOut    = "left %d words out of the prompt · the budget is %d tokens"

	ErrTooLarge        = "that file is %s · the limit is 4 GB"
	ErrTooLong         = "that recording is %s long · the limit is 3 hours"
	ErrNotMedia        = "that is not an audio or a video file"
	ErrNoSound         = "that file has no sound"
	ErrNoProbe         = "ffprobe is not installed"
	ErrProbeTimeout    = "ffprobe did not finish"
	ErrQueueFull       = "you have %d recordings waiting · the limit is %d"
	ErrDiskFull        = "the server is nearly full · try again when the queue is shorter"
	ErrCutShort        = "the upload was cut short · try again"
	ErrExtract         = "the sound could not be extracted: %s"
	ErrEngine          = "the engine refused the file: %s"
	ErrEngineStopped   = "the engine stopped %d times on this recording · it may be damaged"
	ErrNoSuch          = "there is no recording with that number"
	ErrCancelFirst     = "that recording is being transcribed · cancel it first"
	ErrQueueChanged    = "the queue changed · here it is again"
	ErrVocab           = "the vocabulary could not be read: %s"
	ErrVocabTooLarge   = "%d bytes · the limit is %d"
	ErrVocabNotUTF8    = "the file is not UTF-8"
	ErrVocabNUL        = "the file holds a NUL byte"
	ErrArchive         = "The saved archive could not be read."
	ErrArchiveRefused  = "the archive refused it: %s · the recording stays on the server"
	ErrArchiveNoAnswer = "The archive does not answer, so nothing was saved."
	// ErrArchiveForbidden is the one answer for an address that names a
	// place the service uses itself. It does not say which place it is, so
	// that it cannot be used to find out.
	ErrArchiveForbidden = "That address is not one the archive may use."
	ErrArchiveAddress   = "That address cannot be used for an archive."
	ErrArchiveNotSaved  = "The archive could not be saved."
	ArchiveSaved        = "the archive answers · saved"
	ErrSession          = "your session ended · sign in again"
	ErrSignIn           = "the sign-in could not be finished · try again"
	SignedOut           = "you are signed out · sign in again"
	NoSpeech            = "no speech found in this recording"
	Unsure              = "the model was unsure"

	// The sign-in page and the two doors (spec §3.2 and §3.4).
	SignInTitle       = "sign in"
	SignInUser        = "username"
	SignInPassword    = "password"
	SignInSubmit      = "sign in"
	SignInProvider    = "sign in with the house's account"
	SignInFirst       = "make the first account"
	SignInFirstSubmit = "make the account"
	// The wrong name, the wrong password and the account that is switched
	// off answer the same sentence, so that the answer tells nothing about
	// which names are real.
	ErrSignInWrong = "the name or the password is wrong"
	// ErrSignInLocked is the answer of a name that had too many wrong tries
	// in a row. Any name is locked this way, so it tells nothing about
	// which names are real.
	ErrSignInLocked = "That name had too many wrong tries. Wait a minute and try again."
	// ErrSignInTooLarge is the answer of a sign-in form far larger than any
	// name and password.
	ErrSignInTooLarge = "The form was too large to be a name and a password. Shorten them and try again."
	// ErrSignInName is the answer of a name that cannot be the name of an
	// account.
	ErrSignInName = "the name needs a letter or a digit"
	// ErrSignInTaken is the answer of a provider that names itself like an
	// account of the house. The account is not taken over.
	ErrSignInTaken = "there is already an account with the name %s · sign in with your password and link the house's sign-in on your profile"
	// ErrProviderTaken is the answer of a link whose provider's name is
	// already on another account.
	ErrProviderTaken = "the house's sign-in is already on another account"
	// ErrAccountExists is the answer of a first account that is not the
	// first one any more.
	ErrAccountExists = "there is already an account"
	ErrCopy          = "the transcript could not be put on the clipboard"
	AppPassword      = "Nextcloud app password, not the account password"

	// The sentences of the server's own failures. They are visible as well:
	// the browser writes a refusal into the footer.
	ErrModeUnknown     = "the mode is not known"
	ErrLanguageUnknown = "the language is not known"
	ErrQueueUnreadable = "the queue could not be read"
	ErrStoreFailed     = "the recording could not be stored"
	ErrWriteFailed     = "the recording could not be written"
	ErrJobFailed       = "the recording could not be queued"
	ErrActionFailed    = "the recording could not be changed"
	ErrOrderUnreadable = "the new order could not be read"
	ErrReorderFailed   = "the queue could not be reordered"
	ErrPageFailed      = "the page could not be drawn"

	ConfirmDelete    = "delete this recording?"
	ConfirmDeleteWhy = "its transcript goes with it."
	ConfirmCancel    = "cancel the transcription?"
	ConfirmCancelWhy = "the engine stops and the recording is deleted."
	ConfirmRemove    = "remove your archive?"
	ConfirmRemoveWhy = "%d recordings wait for it · they will be deleted."
	KeepIt           = "keep it"

	// The profile page (spec §4).
	SecProfile        = "profile"
	ProfileName       = "name"
	ProfileDisplay    = "display name"
	ProfileUsername   = "username"
	ProfileSave       = "save"
	ProfileNumbers    = "numbers"
	ProfileCount      = "%d recordings · %d words · %d minutes"
	ProfilePassword   = "password"
	ProfilePassword2  = "password again"
	ProfileSet        = "set the password"
	ProfileChange     = "change the password"
	ProfileHas        = "your account has a password of its own"
	ProfileHasNot     = "your account has no password of its own"
	ProfileLink       = "the house's sign-in"
	ProfileLinked     = "your account is linked to the house's sign-in"
	ProfileNotLinked  = "your account is not linked to the house's sign-in"
	ProfileLinkBtn    = "link the house's sign-in"
	ProfileUnlinkBtn  = "take the link away"
	ProfileDanger     = "your recordings"
	ProfileDangerBtn  = "delete all my recordings"
	ProfileDangerWhy  = "your recordings, their transcripts and their files go away · your account, your vocabulary and your archive stay"
	ProfileSignOut    = "sign out"
	ProfileSaved      = "saved"
	ProfileDeleted    = "your recordings are gone"
	ErrNameEmpty      = "the name may not be empty"
	ErrNoAccount      = "There is no account with that name."
	ErrPasswordEmpty  = "the password may not be empty"
	ErrPasswordDiffer = "the two passwords are not the same"

	// ProfileDeletedStayed says how many recordings the deletion left: they
	// are at the engine, and the engine's worker holds their files.
	ProfileDeletedStayed = "Your other recordings are gone, but %d at the engine stayed. Delete again when they are done."

	// The panel of the admin (spec §6).
	SecAdminAccounts    = "the accounts"
	SecAdminState       = "the state of the service"
	SecAdminHouse       = "the housekeeping"
	SecAdminNew         = "make a local account"
	SecAdminPassword    = "give an account a password"
	AdminPasswordSubmit = "set the password"
	AdminHouseEmpty     = "nothing needs a person"
	AdminRecordings     = "recordings"
	AdminNewSubmit      = "make the account"
	AdminMake           = "make an admin"
	AdminNo             = "take the admin flag away"
	AdminSwitchOff      = "switch the account off"
	AdminSwitchOn       = "let the account in again"
	AdminEngines        = "check the engines"
	AdminEnginesAnswer  = "asked %d engines"
	AdminEngineAnswer   = "answered %d"
	AdminEngineNoAnswer = "no answer: %v"
	AdminJob            = "job"
	AdminWhose          = "whose"
	AdminState          = "state"
	AdminReason         = "reason"
	AdminRequeue        = "back into the queue"
	AdminRetry          = "try the archive again"
	AdminFlag           = "admin"
	AdminHung           = "the worker died"
	AdminDisk           = "disk · %s free of %s"
	AdminMemory         = "memory · %s"
	AdminWorkers        = "workers · %d of %d busy"
	AdminJobs           = "jobs · %d waiting · %d running · %d done"
	AdminUnknown        = "unknown: %v"
	ErrNotAdmin         = "this page is for the admins"
	// ErrOwnFlags refuses a change of the admin's own flags: an admin who
	// switched themselves off or took their own flag could leave the house
	// without a panel.
	ErrOwnFlags = "You cannot switch off your own account or take your own admin flag."
	// ErrNotRunning refuses to put a recording back into the queue when no
	// worker has lost it: the panel showed an old state.
	ErrNotRunning = "That recording is not hung, so it was not put back into the queue. Reload the page."
	// ErrNotWaiting refuses a retry of a recording that does not wait for an
	// archive: the panel showed an old state.
	ErrNotWaiting = "That recording does not wait for an archive, so nothing was tried again. Reload the page."
)
