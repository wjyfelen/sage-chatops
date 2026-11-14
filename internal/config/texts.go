package config

import "strings"

// Texts are every user-visible string the bot posts. "{name}" markers are
// filled in by Fill; unknown markers stay as they are.
type Texts struct {
	TagAnswer   string `json:"tag_answer"`
	TagApproval string `json:"tag_approval"`
	TagFailed   string `json:"tag_failed"`
	TagInfo     string `json:"tag_info"`

	AnswerFooter string `json:"answer_footer"` // {elapsed} {profile}
	Progress     string `json:"progress"`      // {elapsed}
	Timeout      string `json:"timeout"`       // {limit}
	Failed       string `json:"failed"`        // {reason}
	Aborted      string `json:"aborted"`
	Idle         string `json:"idle"`
	FreshStart   string `json:"fresh_start"`

	ApprovalHeading string `json:"approval_heading"`
	ApprovalHint    string `json:"approval_hint"` // {approve} {reject}
	ApprovalOff     string `json:"approval_off"`
	Rejected        string `json:"rejected"`
	NotApprover     string `json:"not_approver"`
	Superseded      string `json:"superseded"`
	ApprovalBusy    string `json:"approval_busy"`

	RelayLabel  string `json:"relay_label"`  // header subtitle of thread replies; empty = none
	RelayFooter string `json:"relay_footer"` // extra footer line of thread replies; empty = none
	ThreadLost  string `json:"thread_lost"`  // {attempts} {link}
	Withheld    string `json:"withheld"`

	AuthTitle    string `json:"auth_title"`
	AuthBody     string `json:"auth_body"`
	StartupTitle string `json:"startup_title"`
	StartupBody  string `json:"startup_body"` // {home} {reason}

	ProfileTitle   string `json:"profile_title"`
	ProfileHint    string `json:"profile_hint"` // {command}
	ProfileReady   string `json:"profile_ready"`
	ProfileDown    string `json:"profile_down"` // {reason}
	ProfileNone    string `json:"profile_none"`
	ProfileUnknown string `json:"profile_unknown"` // {name} {command}
	ProfileRefused string `json:"profile_refused"` // {name} {reason}
	ProfileSaved   string `json:"profile_saved"`   // {name}
	ProfileError   string `json:"profile_error"`   // {reason}
}

func (t *Texts) defaults() []strField {
	return []strField{
		{&t.TagAnswer, "Answer"}, {&t.TagApproval, "Approval needed"}, {&t.TagFailed, "Failed"}, {&t.TagInfo, "Info"},
		{&t.AnswerFooter, "{elapsed} · {profile}"},
		{&t.Progress, "Still on it: {elapsed} elapsed."},
		{&t.Timeout, "No answer within {limit}, so the run was stopped. Try a narrower question."},
		{&t.Failed, "The run ended with an error: {reason}"},
		{&t.Aborted, "Run stopped."},
		{&t.Idle, "There is no run to stop here."},
		{&t.FreshStart, "Earlier conversation could not be resumed; this answer starts from scratch."},
		{&t.ApprovalHeading, "Changes waiting for approval"},
		{&t.ApprovalHint, "Mention me with `{approve}` to run them once, or `{reject}` to drop them."},
		{&t.ApprovalOff, "Approval words are not configured for this bot, so these changes cannot be run from the chat."},
		{&t.Rejected, "Pending changes dropped."},
		{&t.NotApprover, "Only an approver of this chat can run or drop these changes; they are still waiting."},
		{&t.Superseded, "A newer question replaced the changes that were waiting for approval."},
		{&t.ApprovalBusy, "Other changes are already waiting for an approver here, so these were not queued. Ask again once those are approved, dropped or expired."},
		{&t.ThreadLost, "A reply for a thread question could not be posted there after {attempts} attempts. {link}"},
		{&t.Withheld, "The outbound filter held this reply back."},
		{&t.AuthTitle, "IM sign-in needed"},
		{&t.AuthBody, "The bot has stopped seeing new messages here because the IM CLI on its host is signed out. Signing in again is enough: questions asked in the meantime are picked up from the saved read position."},
		{&t.StartupTitle, "Bot is not running"},
		{&t.StartupBody, "Claude Code did not answer a health check (home: {home}). Sign in with that home on the bot host; the service manager retries the start. Detail: {reason}"},
		{&t.ProfileTitle, "Profiles"},
		{&t.ProfileHint, "Send `{command} <number>` or `{command} <exact name>` to switch."},
		{&t.ProfileReady, "ready"},
		{&t.ProfileDown, "unavailable ({reason})"},
		{&t.ProfileNone, "No profiles are configured."},
		{&t.ProfileUnknown, "There is no profile `{name}`. Send `{command}` for the list."},
		{&t.ProfileRefused, "Profile `{name}` failed its health check, so nothing changed: {reason}"},
		{&t.ProfileSaved, "This chat now uses profile `{name}`."},
		{&t.ProfileError, "The switch could not be saved: {reason}"},
	}
}

func (t *Texts) fill() {
	for _, f := range t.defaults() {
		if *f.p == "" {
			*f.p = f.v
		}
	}
}

// Fill replaces "{key}" markers in s; kv alternates key and value.
func Fill(s string, kv ...string) string {
	pairs := make([]string, 0, len(kv))
	for i := 0; i+1 < len(kv); i += 2 {
		pairs = append(pairs, "{"+kv[i]+"}", kv[i+1])
	}
	return strings.NewReplacer(pairs...).Replace(s)
}
