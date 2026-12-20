package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"connectrpc.com/connect"

	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
)

// When a conversation is deleted, everything the browser keeps for it goes too (R13): its agent pages and its
// isolated browsing context (live, and the cookies saved on disk), the logins shared with it, its pending notices
// and its leases. sdk/go/convlife follows the conversation store: deletions as they happen, and on each (re)connect
// the whole list, to drop what belongs to conversations deleted while the plugin was not running.

// forgetConversation drops what the browser keeps for one deleted conversation.
func (h *Handler) forgetConversation(ctx context.Context, convID string) {
	convID = strings.TrimSpace(convID)
	if convID == "" {
		return
	}
	for _, ps := range h.agentConvPages(convID) {
		if _, err := h.CloseBrowserPage(ctx, connect.NewRequest(&browserv1.CloseBrowserPageRequest{PageId: ps.id, Force: true})); err != nil {
			log.Printf("[browser] close page %s of deleted conversation %s: %v", ps.id, convID, err)
		}
	}
	h.mu.Lock()
	bctxID := h.isolatedCtxByCv[convID]
	delete(h.isolatedCtxByCv, convID)
	br := h.browser
	h.mu.Unlock()
	h.browsingOwners.Delete(convID)
	if br != nil && bctxID != "" {
		dCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if err := br.Call(dCtx, "", "Target.disposeBrowserContext", map[string]any{"browserContextId": bctxID}, nil); err != nil && !isTargetAlreadyGoneErr(err) {
			log.Printf("[browser] dispose the browsing context of deleted conversation %s: %v", convID, err)
		}
		cancel()
	}
	if err := h.dropStoredConversation(convID); err != nil {
		log.Printf("[browser] drop the stored data of deleted conversation %s: %v", convID, err)
	}
}

// dropStoredConversation removes the conversation's saved cookies, shares, notices and leases.
func (h *Handler) dropStoredConversation(convID string) error {
	var errs []error
	if err := os.Remove(h.stores.contextCookiePath(convID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	if cur, _ := h.stores.shares.Get(); hasShareOf(cur, convID) {
		if _, _, err := h.stores.shares.Update(0, func(cur persistedSharesFile) (persistedSharesFile, error) {
			kept := make([]persistedShare, 0, len(cur.Shares))
			for _, s := range cur.Shares {
				if s.ConversationID != convID {
					kept = append(kept, s)
				}
			}
			cur.Shares = kept
			return cur, nil
		}); err != nil {
			errs = append(errs, fmt.Errorf("shares: %w", err))
		}
	}
	if cur, _ := h.stores.notices.Get(); len(cur.Conversations[convID]) > 0 {
		if _, _, err := h.stores.notices.Update(0, func(cur persistedAgentNotices) (persistedAgentNotices, error) {
			delete(cur.Conversations, convID)
			return cur, nil
		}); err != nil {
			errs = append(errs, fmt.Errorf("notices: %w", err))
		}
	}
	if cur, _ := h.stores.leases.Get(); hasLeaseOf(cur, convID) {
		if _, _, err := h.stores.leases.Update(0, func(cur persistedLeasesFile) (persistedLeasesFile, error) {
			kept := make([]persistedLease, 0, len(cur.Leases))
			for _, l := range cur.Leases {
				if l.ConversationID != convID {
					kept = append(kept, l)
				}
			}
			cur.Leases = kept
			return cur, nil
		}); err != nil {
			errs = append(errs, fmt.Errorf("leases: %w", err))
		}
	}
	return errors.Join(errs...)
}

func hasShareOf(f persistedSharesFile, convID string) bool {
	for _, s := range f.Shares {
		if s.ConversationID == convID {
			return true
		}
	}
	return false
}

func hasLeaseOf(f persistedLeasesFile, convID string) bool {
	for _, l := range f.Leases {
		if l.ConversationID == convID {
			return true
		}
	}
	return false
}

// storedConversations is every conversation the browser keeps something for.
func (h *Handler) storedConversations() (map[string]bool, error) {
	out := map[string]bool{}
	entries, err := os.ReadDir(filepath.Dir(h.stores.contextCookiePath("x")))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, e := range entries {
		if name, ok := strings.CutSuffix(e.Name(), ".json"); ok && !e.IsDir() {
			out[name] = true
		}
	}
	shares, _ := h.stores.shares.Get()
	for _, s := range shares.Shares {
		out[s.ConversationID] = true
	}
	notices, _ := h.stores.notices.Get()
	for id := range notices.Conversations {
		out[id] = true
	}
	leases, _ := h.stores.leases.Get()
	for _, l := range leases.Leases {
		out[l.ConversationID] = true
	}
	return out, nil
}

// dropDeletedConversations forgets what belongs to conversations not in the whole list of existing ones
// (convlife.Follow calls it each time the directory stream connects).
func (h *Handler) dropDeletedConversations(ctx context.Context, existing map[string]bool) {
	stored, err := h.storedConversations()
	if err != nil {
		log.Printf("[browser] list what is kept per conversation: %v", err)
		return
	}
	for id := range stored {
		if !existing[id] && !existing[unsanitizedConversationID(id, existing)] {
			h.forgetConversation(ctx, id)
		}
	}
}

// unsanitizedConversationID maps a cookie file's name back to the conversation it was saved for (names are
// sanitized for the file system; a conversation id normally comes through unchanged).
func unsanitizedConversationID(name string, existing map[string]bool) string {
	for id := range existing {
		if sanitizeFilename(id) == name {
			return id
		}
	}
	return name
}
