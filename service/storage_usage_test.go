package service

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"connectrpc.com/connect"

	storagev1 "vantaloom.dev/proto/gen/vantaloom/storage/v1"
)

func TestBrowserStorageUsageAndCleaning(t *testing.T) {
	data := t.TempDir()
	root := filepath.Join(data, "browser")
	put := func(rel string, n int, age time.Duration) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, make([]byte, n), 0o644); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		_ = os.Chtimes(p, at, at)
	}
	put("contexts/c-live.json", 10, time.Hour)
	put("contexts/c-gone.json", 20, time.Hour)
	put("contexts/c-new.json", 30, 0)
	put("profile/Default/Cookies", 5000, time.Hour)
	put("history.json", 7, time.Hour)

	u := NewStorageUsage(data)
	res, err := u.ReportStorageUsage(context.Background(), connect.NewRequest(&storagev1.ReportStorageUsageRequest{LiveConversationIds: []string{"c-live"}, LiveKnown: true}))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]*storagev1.StorageUsageItem{}
	for _, it := range res.Msg.GetItems() {
		got[it.GetCategory()+"/"+it.GetConversationId()] = it
	}
	if it := got["browser-state/c-live"]; it == nil || it.GetOrphan() || it.GetLogicalBytes() != 10 {
		t.Fatalf("live state: %+v", it)
	}
	if it := got["browser-state/c-gone"]; it == nil || !it.GetOrphan() {
		t.Fatalf("gone state: %+v", it)
	}
	if it := got["browser-state/c-new"]; it == nil || it.GetOrphan() {
		t.Fatalf("fresh state must not be an orphan: %+v", it)
	}
	if it := got["browser-profile/"]; it == nil || it.GetLogicalBytes() != 5000 {
		t.Fatalf("profile: %+v", it)
	}
	if it := got["browser-settings/"]; it == nil || it.GetLogicalBytes() != 7 {
		t.Fatalf("settings: %+v", it)
	}
	clean, err := u.CleanStorageOrphans(context.Background(), connect.NewRequest(&storagev1.CleanStorageOrphansRequest{LiveConversationIds: []string{"c-live"}}))
	if err != nil || clean.Msg.GetRemoved() != 1 {
		t.Fatalf("clean: %+v %v", clean, err)
	}
	for name, want := range map[string]bool{"c-live": true, "c-gone": false, "c-new": true} {
		_, err := os.Stat(filepath.Join(root, "contexts", name+".json"))
		if (err == nil) != want {
			t.Fatalf("%s present=%v want %v", name, err == nil, want)
		}
	}
}
