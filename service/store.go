// Package service implements `vantaloom.plugins.browser.v1.BrowserService`.
package service

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"

	"vantaloom.dev/plugins/browser/cdp"
	commonv1 "vantaloom.dev/proto/gen/vantaloom/common/v1"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
	"vantaloom.dev/sdk/go/config"
)

type persistedSettings struct {
	SearchEngine         string                  `json:"searchEngine"`
	CustomEngines        []persistedSearchEngine `json:"customEngines"`
	CustomExecutablePath string                  `json:"customExecutablePath,omitempty"`
	ExtraFlags           []string                `json:"extraFlags,omitempty"`
	Locale               string                  `json:"locale,omitempty"`
	DownloadDir          string                  `json:"downloadDir,omitempty"`
}

type persistedSearchEngine struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

type persistedShare struct {
	ID              string `json:"id"`
	ConversationID  string `json:"conversationId"`
	Site            string `json:"site"`
	GrantedAtUnixMs int64  `json:"grantedAtUnixMs"`
	Via             string `json:"via"`
}

type persistedSharesFile struct {
	Shares []persistedShare `json:"shares"`
}

type persistedLease struct {
	PageID         string `json:"pageId"`
	ConversationID string `json:"conversationId"`
	Control        string `json:"control"` // agent | human
	AgentName      string `json:"agentName"`
	URL            string `json:"url"`
	Title          string `json:"title"`
}

type persistedLeasesFile struct {
	Leases []persistedLease `json:"leases"`
}

type persistedHistoryEntry struct {
	URL             string `json:"url"`
	Title           string `json:"title"`
	Favicon         string `json:"favicon,omitempty"`
	VisitedAtUnixMs int64  `json:"visitedAtUnixMs"`
}

type persistedHistoryFile struct {
	Entries []persistedHistoryEntry `json:"entries"`
}

type cdpCookieParam struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain,omitempty"`
	Path     string  `json:"path,omitempty"`
	Secure   bool    `json:"secure,omitempty"`
	HTTPOnly bool    `json:"httpOnly,omitempty"`
	SameSite string  `json:"sameSite,omitempty"`
	Expires  float64 `json:"expires,omitempty"`
}

type persistedContextCookies struct {
	Cookies []cdpCookieParam `json:"cookies"`
}

var safeFileCharsRe = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

func sanitizeFilename(s string) string {
	cleaned := safeFileCharsRe.ReplaceAllString(strings.TrimSpace(s), "_")
	if cleaned == "" {
		return "unknown"
	}
	if len(cleaned) > 96 {
		cleaned = cleaned[:96]
	}
	return cleaned
}

type persistentStores struct {
	rootDir  string
	settings *config.Store[persistedSettings]
	shares   *config.Store[persistedSharesFile]
	leases   *config.Store[persistedLeasesFile]
	history  *config.Store[persistedHistoryFile]
	notices  *config.Store[persistedAgentNotices]
}

func openStores(dataDir string) (*persistentStores, error) {
	root := filepath.Join(dataDir, "browser")
	settings, err := config.LoadStore(filepath.Join(root, "settings.json"), persistedSettings{
		SearchEngine:  "bing",
		CustomEngines: []persistedSearchEngine{},
	})
	if err != nil {
		return nil, err
	}
	shares, err := config.LoadStore(filepath.Join(root, "shares.json"), persistedSharesFile{})
	if err != nil {
		return nil, err
	}
	leases, err := config.LoadStore(filepath.Join(root, "leases.json"), persistedLeasesFile{})
	if err != nil {
		return nil, err
	}
	history, err := config.LoadStore(filepath.Join(root, "history.json"), persistedHistoryFile{})
	if err != nil {
		return nil, err
	}
	notices, err := config.LoadStore(filepath.Join(root, "agent-notices.json"), persistedAgentNotices{})
	if err != nil {
		return nil, err
	}
	return &persistentStores{
		rootDir:  root,
		settings: settings,
		shares:   shares,
		leases:   leases,
		history:  history,
		notices:  notices,
	}, nil
}

func (s *persistentStores) contextCookiePath(conversationID string) string {
	return filepath.Join(s.rootDir, "contexts", sanitizeFilename(conversationID)+".json")
}

func defaultDownloadDir(dataDir string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dl := filepath.Join(home, "Downloads")
		if st, sErr := os.Stat(dl); sErr == nil && st.IsDir() {
			return dl
		}
	}
	return filepath.Join(dataDir, "browser", "downloads")
}

func siteOfURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	return strings.TrimPrefix(host, "www.")
}

func cookieMatchesSite(cookieDomain string, site string) bool {
	cd := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(cookieDomain)), ".")
	st := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(site)), ".")
	if cd == "" || st == "" {
		return false
	}
	return cd == st || strings.HasSuffix(cd, "."+st) || strings.HasSuffix(st, "."+cd)
}

func classifyURLSecurity(rawURL string) browserv1.BrowserSecurityLevel {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" || strings.HasPrefix(rawURL, "about:") || strings.HasPrefix(rawURL, "chrome:") || strings.HasPrefix(rawURL, "data:") || strings.HasPrefix(rawURL, "blob:") {
		return browserv1.BrowserSecurityLevel_BROWSER_SECURITY_LEVEL_INTERNAL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return browserv1.BrowserSecurityLevel_BROWSER_SECURITY_LEVEL_INTERNAL
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return browserv1.BrowserSecurityLevel_BROWSER_SECURITY_LEVEL_SECURE
	case "file":
		return browserv1.BrowserSecurityLevel_BROWSER_SECURITY_LEVEL_LOCAL
	case "http":
		h := strings.ToLower(u.Hostname())
		if h == "localhost" || h == "127.0.0.1" || h == "::1" || strings.HasSuffix(h, ".localhost") {
			return browserv1.BrowserSecurityLevel_BROWSER_SECURITY_LEVEL_LOCAL
		}
		return browserv1.BrowserSecurityLevel_BROWSER_SECURITY_LEVEL_INSECURE
	default:
		return browserv1.BrowserSecurityLevel_BROWSER_SECURITY_LEVEL_INTERNAL
	}
}

func protoSettings(st persistedSettings) *browserv1.BrowserSettingsInfo {
	out := &browserv1.BrowserSettingsInfo{
		SearchEngine:         st.SearchEngine,
		CustomEngines:        make([]*browserv1.BrowserSearchEngineItem, len(st.CustomEngines)),
		CustomExecutablePath: st.CustomExecutablePath,
		ExtraFlags:           slices.Clone(st.ExtraFlags),
		Locale:               st.Locale,
		DownloadDir:          st.DownloadDir,
	}
	for i, ce := range st.CustomEngines {
		out.CustomEngines[i] = &browserv1.BrowserSearchEngineItem{Id: ce.ID, Name: ce.Name, Url: ce.URL}
	}
	return out
}

func protoShares(sh []persistedShare) []*browserv1.BrowserShareInfo {
	out := make([]*browserv1.BrowserShareInfo, len(sh))
	for i, s := range sh {
		out[i] = &browserv1.BrowserShareInfo{
			Id:              s.ID,
			ConversationId:  s.ConversationID,
			Site:            s.Site,
			GrantedAtUnixMs: s.GrantedAtUnixMs,
			Via:             s.Via,
		}
	}
	return out
}

func protoHistoryEntries(entries []persistedHistoryEntry) []*browserv1.BrowserHistoryEntry {
	out := make([]*browserv1.BrowserHistoryEntry, len(entries))
	for i, e := range entries {
		out[i] = &browserv1.BrowserHistoryEntry{
			Url:             e.URL,
			Title:           e.Title,
			Favicon:         e.Favicon,
			VisitedAtUnixMs: e.VisitedAtUnixMs,
		}
	}
	return out
}

func (h *Handler) UpdateBrowserSettings(
	_ context.Context,
	req *connect.Request[browserv1.UpdateBrowserSettingsRequest],
) (*connect.Response[browserv1.UpdateBrowserSettingsResponse], error) {
	invalidateKernel := req.Msg.CustomExecutablePath != nil || req.Msg.GetReplaceExtraFlags() || req.Msg.Locale != nil
	next, _, err := h.stores.settings.Update(0, func(cur persistedSettings) (persistedSettings, error) {
		if req.Msg.GetSearchEngine() != "" {
			cur.SearchEngine = req.Msg.GetSearchEngine()
		}
		if req.Msg.GetReplaceCustomEngines() || len(req.Msg.GetCustomEngines()) > 0 {
			customs := make([]persistedSearchEngine, 0, len(req.Msg.GetCustomEngines()))
			for _, ce := range req.Msg.GetCustomEngines() {
				if ce.GetId() != "" && ce.GetName() != "" && ce.GetUrl() != "" {
					customs = append(customs, persistedSearchEngine{ID: ce.GetId(), Name: ce.GetName(), URL: ce.GetUrl()})
				}
			}
			cur.CustomEngines = customs
		}
		if req.Msg.CustomExecutablePath != nil {
			cur.CustomExecutablePath = strings.TrimSpace(req.Msg.GetCustomExecutablePath())
		}
		if req.Msg.GetReplaceExtraFlags() {
			var flags []string
			for _, fl := range req.Msg.GetExtraFlags() {
				if t := strings.TrimSpace(fl); t != "" {
					flags = append(flags, t)
				}
			}
			cur.ExtraFlags = flags
		}
		if req.Msg.Locale != nil {
			cur.Locale = strings.TrimSpace(req.Msg.GetLocale())
		}
		if req.Msg.DownloadDir != nil {
			cur.DownloadDir = strings.TrimSpace(req.Msg.GetDownloadDir())
		}
		return cur, nil
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	if invalidateKernel {
		var idleBr *cdp.Browser
		h.mu.Lock()
		h.resolvedKernel = nil
		if len(h.pages) == 0 && h.browser != nil {
			idleBr = h.browser
			h.browser = nil
		}
		h.mu.Unlock()
		if idleBr != nil {
			_ = idleBr.Close()
		}
	}
	out := protoSettings(next)
	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind:     browserv1.BrowserEventKind_BROWSER_EVENT_KIND_SETTINGS_UPDATED,
		Settings: out,
	})
	return connect.NewResponse(&browserv1.UpdateBrowserSettingsResponse{Settings: out}), nil
}

func (h *Handler) buildSnapshotResponse() *browserv1.GetBrowserSnapshotResponse {
	stVal, _ := h.stores.settings.Get()
	shVal, _ := h.stores.shares.Get()
	hiVal, _ := h.stores.history.Get()

	h.mu.RLock()
	ki := cloneKernelInfo(h.kernelInfo)
	pages := make([]*browserv1.BrowserPageInfo, 0, len(h.pageOrder))
	for _, id := range h.pageOrder {
		if ps := h.pages[id]; ps != nil {
			ps.mu.Lock()
			pages = append(pages, ps.cloneProtoLocked())
			ps.mu.Unlock()
		}
	}
	dls := make([]*browserv1.BrowserDownloadInfo, 0, len(h.downloadOrder))
	for _, gid := range h.downloadOrder {
		if dl := h.downloads[gid]; dl != nil {
			dls = append(dls, dl.info.CloneVT())
		}
	}
	h.mu.RUnlock()

	return &browserv1.GetBrowserSnapshotResponse{
		Resource: &commonv1.ResourceMeta{
			Revision:        h.revSeq.Add(1),
			UpdatedAtUnixMs: time.Now().UnixMilli(),
		},
		Kernel:    ki,
		Pages:     pages,
		Downloads: dls,
		Shares:    protoShares(shVal.Shares),
		Settings:  protoSettings(stVal),
		History:   protoHistoryEntries(hiVal.Entries),
	}
}

func (h *Handler) GetBrowserSnapshot(_ context.Context, _ *connect.Request[browserv1.GetBrowserSnapshotRequest]) (*connect.Response[browserv1.GetBrowserSnapshotResponse], error) {
	return connect.NewResponse(h.buildSnapshotResponse()), nil
}
