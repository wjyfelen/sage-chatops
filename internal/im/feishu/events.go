package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/wjyfelen/sage-chatops/internal/execx"
	"github.com/wjyfelen/sage-chatops/internal/im"
)

// EventSource consumes lark-cli's long-connection event stream
// (`lark-cli event consume im.message.receive_v1`) and turns every message
// event into the same im.Message the polling reader produces.
//
// The stream is started as a child process and, because events sent while the
// connection is down are not replayed by the platform, the bot keeps a slow
// polling reconciliation loop running next to it.
type EventSource struct {
	Bin  string
	Args []string
	Cmd  execx.Streamer
	// Env is added to every start of the consumer. It carries GuardSkipEnv
	// so the optional lark-cli shim does not hold its token lock for the
	// lifetime of the stream (the stream itself uses the app bot identity,
	// not the operator token).
	Env []string
	Log *slog.Logger
	// Retry is the first reconnect delay; it doubles per failed start up to
	// RetryMax. A start that delivers at least one event resets it.
	Retry    time.Duration
	RetryMax time.Duration
}

var _ im.EventSource = (*EventSource)(nil)

// Run keeps the event stream alive until ctx is done. A disconnect is
// expected (network, token refresh on the host) and is retried with backoff;
// the polling fallback covers the gap.
func (s *EventSource) Run(ctx context.Context, deliver func(im.Message)) error {
	if s.Cmd == nil || s.Bin == "" {
		return errors.New("event source is not configured")
	}
	log := s.Log
	if log == nil {
		log = slog.Default()
	}
	retry := s.Retry
	if retry <= 0 {
		retry = 5 * time.Second
	}
	retryMax := s.RetryMax
	if retryMax < retry {
		retryMax = 60 * time.Second
	}
	misses := 0
	for {
		healthy := false
		started := time.Now()
		log.Info("event stream connecting")
		res, err := s.Cmd.Stream(ctx, execx.Spec{Name: s.Bin, Args: s.Args, Env: s.Env}, func(line []byte) {
			m, ok, perr := parseEvent(line)
			if perr != nil {
				log.Warn("event line ignored", "err", perr)
				return
			}
			if !ok {
				return
			}
			healthy = true
			deliver(m)
		})
		if ctx.Err() != nil {
			return nil
		}
		reason := "event stream ended"
		if err != nil {
			reason = err.Error()
		} else if res.ExitCode != 0 {
			reason = fmt.Sprintf("exit=%d", res.ExitCode)
		}
		if stderr := strings.TrimSpace(string(res.Stderr)); stderr != "" {
			log.Error("event stream stopped", "reason", reason, "stderr", clip(stderr, 500))
		} else {
			log.Error("event stream stopped", "reason", reason)
		}
		if healthy || time.Since(started) >= retry {
			misses = 0
		} else {
			misses++
		}
		wait := retry
		for i := 1; i < misses && wait < retryMax; i++ {
			wait *= 2
		}
		if wait > retryMax {
			wait = retryMax
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

type eventMention struct {
	Key  string     `json:"key"`
	ID   flexString `json:"id"`
	Name string     `json:"name"`
}

type messageEvent struct {
	Type        string         `json:"type"`
	EventID     string         `json:"event_id"`
	MessageID   string         `json:"message_id"`
	CreateTime  flexString     `json:"create_time"`
	ChatID      string         `json:"chat_id"`
	ChatType    string         `json:"chat_type"`
	MessageType string         `json:"message_type"`
	SenderID    flexString     `json:"sender_id"`
	SenderType  string         `json:"sender_type"`
	RootID      string         `json:"root_id"`
	ThreadID    string         `json:"thread_id"`
	ReplyTo     string         `json:"reply_to"`
	Content     string         `json:"content"`
	Mentions    []eventMention `json:"mentions"`
}

// parseEvent decodes one NDJSON line from `lark-cli event consume`. Lines
// that are not message-receive events are ignored (ok=false) without an
// error.
func parseEvent(line []byte) (im.Message, bool, error) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 {
		return im.Message{}, false, nil
	}
	var ev messageEvent
	if err := json.Unmarshal(line, &ev); err != nil {
		return im.Message{}, false, err
	}
	if ev.Type != "" && ev.Type != "im.message.receive_v1" {
		return im.Message{}, false, nil
	}
	if ev.MessageID == "" {
		return im.Message{}, false, nil
	}
	threadID := ev.ThreadID
	if threadID == "" && ev.RootID != "" && ev.RootID != ev.MessageID {
		threadID = ev.RootID
	}
	text := ev.Content
	if ev.MessageType == "interactive" {
		// lark-cli keeps the raw card JSON as a string for interactive
		// messages; other types are already pre-rendered text.
		text = contentText(json.RawMessage(ev.Content))
	}
	m := im.Message{
		ID: ev.MessageID, GroupID: ev.ChatID, ThreadID: threadID, InThread: threadID != "",
		SenderID: string(ev.SenderID), SenderIsBot: isBotSenderType(ev.SenderType),
		Kind: ev.MessageType, Text: text, ImageKeys: imageKeys(ev.Content),
		CreateMs: parseTimeMs(string(ev.CreateTime)),
	}
	for _, mm := range ev.Mentions {
		m.Mentions = append(m.Mentions, im.Mention{ID: string(mm.ID), Key: mm.Key, Name: mm.Name})
	}
	return m, true, nil
}

func isBotSenderType(t string) bool {
	t = strings.ToLower(t)
	return t == "bot" || t == "app"
}
