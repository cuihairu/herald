package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/cuihairu/herald/core"
	"github.com/cuihairu/herald/core/audience"
	"github.com/cuihairu/herald/core/brief"
	"github.com/google/uuid"
)

// APP-M5-02: the briefing send path (app-platform §5.3 — Herald 推给
// 自己). The engine (core/brief) produces snapshots; this face turns one
// snapshot into a normal notification through the existing provider
// chain — full retry and audit semantics for free — addressed to the
// channels the owner bound in the audience registry (`user:<username>`).

// BriefLedger claims brief windows so a repeated trigger — a second
// replica's scheduler or a manual re-fire — cannot deliver the same
// app×window twice. store.DB implements it.
type BriefLedger interface {
	ClaimAppBrief(appID string, until time.Time, mode, status, detail string) (bool, error)
}

// BriefSendResult reports one send attempt. Exactly one of Sent /
// Skipped is set: Skipped carries the diagnosis (already delivered, or
// the owner binds no channel) and nothing went out.
type BriefSendResult struct {
	Sent     bool
	Skipped  string
	Channels []string
	TaskIDs  []string
	Failed   []ChannelError
}

// SetBriefLedger wires the send dedup ledger. Nil (the default) keeps
// SendBrief refusing to send — the no-ledger process must not become
// the one replica that double-sends.
func (s *NotificationService) SetBriefLedger(l BriefLedger) {
	s.briefLedger = l
}

// SendBrief delivers one snapshot to its owner's bound channels. loc
// formats the rendered window times (the schedule's zone; nil falls
// back to UTC). The binding check runs before the ledger claim: an
// unbound owner marks the window skipped (with the diagnosis in the
// row's detail) rather than sent — the window is not retried (the next
// window arrives on schedule; the preview face diagnoses the binding),
// but a later re-fire of the same window cannot silently double-send
// either.
func (s *NotificationService) SendBrief(snap brief.Snapshot, loc *time.Location) (BriefSendResult, error) {
	if s.briefLedger == nil {
		return BriefSendResult{}, fmt.Errorf("brief: send ledger not wired")
	}
	endpoints := s.briefEndpoints(snap.App.Owner)
	if len(endpoints) == 0 {
		diag := fmt.Sprintf("owner %q binds no notification channel", snap.App.Owner)
		if _, err := s.briefLedger.ClaimAppBrief(snap.App.AppID, snap.Win.Until,
			string(snap.Mode), "skipped", diag); err != nil {
			return BriefSendResult{}, err
		}
		return BriefSendResult{Skipped: diag}, nil
	}
	channels := make([]string, 0, len(endpoints))
	for _, ep := range endpoints {
		channels = append(channels, ep.Type+":"+ep.Target)
	}
	claimed, err := s.briefLedger.ClaimAppBrief(snap.App.AppID, snap.Win.Until,
		string(snap.Mode), "sent", "")
	if err != nil {
		return BriefSendResult{}, err
	}
	if !claimed {
		return BriefSendResult{Skipped: "window already delivered"}, nil
	}
	return s.deliverBrief(snap, loc, channels), nil
}

// briefEndpoints resolves the owner's audience binding. A registry that
// does not know the name answers nothing — the unbound arm diagnoses it.
func (s *NotificationService) briefEndpoints(owner string) []audience.Endpoint {
	if s.users == nil || owner == "" {
		return nil
	}
	eps, _ := s.users.ExpandUser(owner)
	return eps
}

// deliverBrief builds the notification — title from the §5.2 header
// line, the rest of the block as the body — and rides the shared
// enqueue half, so group/user reference expansion, the rss projection
// and per-channel failures behave exactly as a direct notification's.
func (s *NotificationService) deliverBrief(snap brief.Snapshot, loc *time.Location, channels []string) BriefSendResult {
	text := brief.Render(snap, loc)
	header, body, _ := strings.Cut(text, "\n")
	n := &core.Notification{
		ID:         uuid.New().String(),
		Type:       "brief",
		Level:      "info",
		AudienceID: snap.App.Owner,
		Channels:   []string{audience.Ref(snap.App.Owner)},
		Content:    &core.DirectContent{Title: header, Body: body},
		Source:     "brief",
		CreatedAt:  time.Now(),
	}
	result := &ProcessResult{NotificationID: n.ID}
	s.enqueue(context.Background(), n, n.Channels, nil, result)
	out := BriefSendResult{Sent: true, Channels: channels, TaskIDs: result.TaskIDs, Failed: result.Failed}
	if len(out.TaskIDs) == 0 && len(out.Failed) > 0 {
		out.Sent = false
		out.Skipped = formatChannelErrors(out.Failed)
	}
	return out
}
