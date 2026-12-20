package service

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"connectrpc.com/connect"

	storagev1 "vantaloom.dev/proto/gen/vantaloom/storage/v1"
	"vantaloom.dev/proto/gen/vantaloom/storage/v1/storagev1connect"
	"vantaloom.dev/sdk/go/diskusage"
)

// StorageUsage is the `storage.usage.browser` provider (L53): per conversation its saved browser state
// (browser/contexts/<conversation>.json); globally the shared browser profile, downloads kept in the data directory
// and the plugin's settings / history. A state file of a deleted conversation is an orphan.
type StorageUsage struct {
	storagev1connect.UnimplementedStorageUsageProviderServiceHandler
	root string
}

func NewStorageUsage(dataDir string) *StorageUsage {
	return &StorageUsage{root: filepath.Join(dataDir, "browser")}
}

const (
	categoryBrowserState    = "browser-state"
	categoryBrowserProfile  = "browser-profile"
	categoryBrowserDownload = "browser-downloads"
	categoryBrowserSettings = "browser-settings"

	// recentlyWritten: a state file this fresh may belong to a conversation created after the live list was read.
	recentlyWritten = time.Minute
)

type contextFile struct {
	name    string // file name without .json (the sanitized conversation id)
	path    string
	modTime time.Time
}

func (u *StorageUsage) contextFiles() ([]contextFile, error) {
	dir := filepath.Join(u.root, "contexts")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []contextFile
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, err
		}
		out = append(out, contextFile{name: strings.TrimSuffix(e.Name(), ".json"), path: filepath.Join(dir, e.Name()), modTime: info.ModTime()})
	}
	return out, nil
}

func liveByFileName(ids []string) map[string]string {
	out := make(map[string]string, len(ids))
	for _, id := range ids {
		out[sanitizeFilename(id)] = id
	}
	return out
}

func (u *StorageUsage) ReportStorageUsage(ctx context.Context, req *connect.Request[storagev1.ReportStorageUsageRequest]) (*connect.Response[storagev1.ReportStorageUsageResponse], error) {
	files, err := u.contextFiles()
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	live := liveByFileName(req.Msg.GetLiveConversationIds())
	out := &storagev1.ReportStorageUsageResponse{OwnedTopLevel: []string{filepath.Base(u.root)}}
	now := time.Now()
	for _, f := range files {
		size, err := diskusage.OfOrEmpty(f.path)
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		it := usageItem(categoryBrowserState, f.path, size)
		if id, ok := live[f.name]; ok {
			it.ConversationId = id
		} else {
			it.ConversationId = f.name
			it.Orphan = req.Msg.GetLiveKnown() && now.Sub(f.modTime) >= recentlyWritten
		}
		out.Items = append(out.Items, it)
	}

	entries, err := os.ReadDir(u.root)
	if errors.Is(err, fs.ErrNotExist) {
		return connect.NewResponse(out), nil
	}
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	var settings diskusage.Size
	for _, e := range entries {
		p := filepath.Join(u.root, e.Name())
		switch e.Name() {
		case "contexts":
			continue
		case "profile", "downloads":
			size, err := diskusage.OfOrEmpty(p)
			if err != nil {
				return nil, connect.NewError(connect.CodeInternal, err)
			}
			category := categoryBrowserProfile
			if e.Name() == "downloads" {
				category = categoryBrowserDownload
			}
			if size.Files > 0 {
				out.Items = append(out.Items, usageItem(category, p, size))
			}
		default:
			size, err := diskusage.OfOrEmpty(p)
			if err != nil {
				return nil, connect.NewError(connect.CodeInternal, err)
			}
			settings.Add(size)
		}
	}
	if settings.Files > 0 {
		out.Items = append(out.Items, usageItem(categoryBrowserSettings, u.root, settings))
	}
	return connect.NewResponse(out), nil
}

func (u *StorageUsage) CleanStorageOrphans(_ context.Context, req *connect.Request[storagev1.CleanStorageOrphansRequest]) (*connect.Response[storagev1.CleanStorageOrphansResponse], error) {
	files, err := u.contextFiles()
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	live := liveByFileName(req.Msg.GetLiveConversationIds())
	out := &storagev1.CleanStorageOrphansResponse{}
	now := time.Now()
	for _, f := range files {
		if _, ok := live[f.name]; ok || now.Sub(f.modTime) < recentlyWritten {
			continue
		}
		size, err := diskusage.OfOrEmpty(f.path)
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		if err := os.Remove(f.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		out.Removed++
		out.FreedBytes += size.Logical
	}
	return connect.NewResponse(out), nil
}

func usageItem(category, path string, size diskusage.Size) *storagev1.StorageUsageItem {
	return &storagev1.StorageUsageItem{
		Category: category, Path: path,
		LogicalBytes: size.Logical, AllocatedBytes: size.Allocated, Files: size.Files,
	}
}
