package service

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"connectrpc.com/connect"

	commonv1 "vantaloom.dev/proto/gen/vantaloom/common/v1"
	acphostv1 "vantaloom.dev/proto/gen/vantaloom/plugins/acp_host/v1"
)

// The agent's mail from the browser (design §4.1, spec L19 §5): things that happened to its pages while it was not
// looking — the user took a page back, a page crashed, the whole browser exited, Vantaloom restarted, a shared login
// was revoked. They do NOT wake the agent: they are kept per conversation (on disk, so a restart keeps them) and
// handed over with the result of that conversation's next browser tool call.
//
// Only two things the agent is waiting on the user for do wake it, through the host's one wake entry
// (acp-host WakeConversation, like finished background commands): the answer to its login request, and the user
// handing a page back after the agent gave up waiting for it.

type persistedAgentNotices struct {
	// conversation id -> notices, oldest first.
	Conversations map[string][]string `json:"conversations"`
}

const maxNoticesPerConversation = 20

// queueAgentNotice keeps an English notice for the conversation's agent until its next browser tool call.
func (h *Handler) queueAgentNotice(convID, text string) {
	convID = strings.TrimSpace(convID)
	text = strings.TrimSpace(text)
	if convID == "" || text == "" {
		return
	}
	_, _, err := h.stores.notices.Update(0, func(cur persistedAgentNotices) (persistedAgentNotices, error) {
		if cur.Conversations == nil {
			cur.Conversations = map[string][]string{}
		}
		list := append(cur.Conversations[convID], text)
		if len(list) > maxNoticesPerConversation {
			list = list[len(list)-maxNoticesPerConversation:]
		}
		cur.Conversations[convID] = list
		return cur, nil
	})
	if err != nil {
		log.Printf("[browser] keep agent notice for %s: %v", convID, err)
	}
}

// takeAgentNotices returns and clears the conversation's pending notices.
func (h *Handler) takeAgentNotices(convID string) []string {
	var out []string
	cur, _ := h.stores.notices.Get()
	if len(cur.Conversations[convID]) == 0 {
		return nil
	}
	_, _, err := h.stores.notices.Update(0, func(cur persistedAgentNotices) (persistedAgentNotices, error) {
		out = cur.Conversations[convID]
		delete(cur.Conversations, convID)
		return cur, nil
	})
	if err != nil {
		log.Printf("[browser] clear agent notices for %s: %v", convID, err)
		return nil
	}
	return out
}

// wakeAgent tells a waiting agent something it asked to hear about. The host decides: next step while it works,
// a new turn when idle, or along with the user's next message after a stop. Without the host (or when it refuses),
// the text is kept as a notice so it is not lost.
func (h *Handler) wakeAgent(convID, label, text string) {
	if h.acpHost == nil {
		h.queueAgentNotice(convID, text)
		return
	}
	ctx, cancel := context.WithTimeout(h.rootCtx, 10*time.Second)
	defer cancel()
	_, err := h.acpHost.WakeConversation(ctx, connect.NewRequest(&acphostv1.WakeConversationRequest{
		Meta:           &commonv1.CommandMeta{TargetNodeId: "local"},
		ConversationId: convID,
		Source:         "browser",
		SourceLabel:    label,
		Text:           text,
	}))
	if err != nil {
		log.Printf("[browser] wake %s: %v", convID, err)
		h.queueAgentNotice(convID, text)
	}
}

// noticeLeftoverLeases turns leases recorded by the previous run into notices: their pages died with that process.
func (h *Handler) noticeLeftoverLeases() {
	cur, _ := h.stores.leases.Get()
	if len(cur.Leases) == 0 {
		return
	}
	byConv := map[string][]persistedLease{}
	var order []string
	for _, l := range cur.Leases {
		if strings.TrimSpace(l.ConversationID) == "" {
			continue
		}
		if _, ok := byConv[l.ConversationID]; !ok {
			order = append(order, l.ConversationID)
		}
		byConv[l.ConversationID] = append(byConv[l.ConversationID], l)
	}
	for _, conv := range order {
		var b strings.Builder
		b.WriteString("Vantaloom (or its browser) restarted. The browser pages you were controlling are gone:")
		for _, l := range byConv[conv] {
			fmt.Fprintf(&b, "\n- %s %q %s", l.PageID, l.Title, l.URL)
		}
		b.WriteString("\nTheir page ids and refs no longer work; open the pages again with vantaloom_browser_open if you still need them.")
		h.queueAgentNotice(conv, b.String())
	}
	_, _, _ = h.stores.leases.Update(0, func(_ persistedLeasesFile) (persistedLeasesFile, error) {
		return persistedLeasesFile{Leases: []persistedLease{}}, nil
	})
}

func pageLabel(title, url string) string {
	if strings.TrimSpace(title) == "" {
		return url
	}
	return fmt.Sprintf("%q %s", title, url)
}
