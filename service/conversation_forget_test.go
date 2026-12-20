package service

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// R13: what the browser keeps for a conversation that no longer exists is dropped; what belongs to existing ones stays
// (reading the whole list, and dropping nothing when it cannot be read, is sdk/go/convlife's, tested there).
func TestDataOfDeletedConversationsIsDropped(t *testing.T) {
	stores, err := openStores(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{
		stores:          stores,
		isolatedCtxByCv: map[string]string{},
		pages:           map[string]*pageSession{},
		agent:           newAgentState(),
	}

	for _, id := range []string{"c-keep", "c-keep-2", "c-gone"} {
		p := stores.contextCookiePath(id)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(`{"data":{"cookies":[]}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UnixMilli()
	if _, _, err := stores.shares.Update(0, func(cur persistedSharesFile) (persistedSharesFile, error) {
		cur.Shares = []persistedShare{{ID: "s1", ConversationID: "c-gone", Site: "a.test", GrantedAtUnixMs: now}, {ID: "s2", ConversationID: "c-keep", Site: "b.test", GrantedAtUnixMs: now}}
		return cur, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := stores.notices.Update(0, func(cur persistedAgentNotices) (persistedAgentNotices, error) {
		cur.Conversations = map[string][]string{"c-gone": {"old"}, "c-keep-2": {"kept"}}
		return cur, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := stores.leases.Update(0, func(cur persistedLeasesFile) (persistedLeasesFile, error) {
		cur.Leases = []persistedLease{{PageID: "p1", ConversationID: "c-gone"}}
		return cur, nil
	}); err != nil {
		t.Fatal(err)
	}

	h.dropDeletedConversations(context.Background(), map[string]bool{"c-keep": true, "c-keep-2": true})
	if _, err := os.Stat(stores.contextCookiePath("c-gone")); !os.IsNotExist(err) {
		t.Fatalf("the deleted conversation's cookies stay: %v", err)
	}
	for _, id := range []string{"c-keep", "c-keep-2"} {
		if _, err := os.Stat(stores.contextCookiePath(id)); err != nil {
			t.Fatalf("%s's cookies were dropped: %v", id, err)
		}
	}
	shares, _ := stores.shares.Get()
	if len(shares.Shares) != 1 || shares.Shares[0].ConversationID != "c-keep" {
		t.Fatalf("shares = %+v", shares.Shares)
	}
	notices, _ := stores.notices.Get()
	if _, ok := notices.Conversations["c-gone"]; ok || len(notices.Conversations["c-keep-2"]) != 1 {
		t.Fatalf("notices = %+v", notices.Conversations)
	}
	leases, _ := stores.leases.Get()
	if len(leases.Leases) != 0 {
		t.Fatalf("leases = %+v", leases.Leases)
	}
}
