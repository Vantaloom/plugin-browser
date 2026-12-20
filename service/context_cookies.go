package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"

	"vantaloom.dev/plugins/browser/cdp"
	browserv1 "vantaloom.dev/proto/gen/vantaloom/plugins/browser/v1"
	"vantaloom.dev/sdk/go/config"
)

func (h *Handler) ensureIsolatedContext(ctx context.Context, br *cdp.Browser, conversationID string) (string, error) {
	convID := strings.TrimSpace(conversationID)
	if convID == "" {
		return "", connect.NewError(connect.CodeInvalidArgument, errors.New("conversation_id is required for isolated browser context"))
	}
	if br == nil {
		return "", connect.NewError(connect.CodeFailedPrecondition, errors.New("browser is not running"))
	}

	h.mu.RLock()
	existing := h.isolatedCtxByCv[convID]
	h.mu.RUnlock()
	if existing != "" {
		return existing, nil
	}

	var res struct {
		BrowserContextID string `json:"browserContextId"`
	}
	if err := br.Call(ctx, "", "Target.createBrowserContext", map[string]any{
		"disposeOnDetach": false,
	}, &res); err != nil {
		return "", err
	}
	bctxID := res.BrowserContextID

	disposeOnErr := func() {
		rbCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = br.Call(rbCtx, "", "Target.disposeBrowserContext", map[string]any{
			"browserContextId": bctxID,
		}, nil)
	}

	cookiePath := h.stores.contextCookiePath(convID)
	st, err := config.LoadStore(cookiePath, persistedContextCookies{})
	if err != nil {
		disposeOnErr()
		return "", err
	}
	saved, _ := st.Get()
	if len(saved.Cookies) > 0 {
		if err := br.Call(ctx, "", "Storage.setCookies", map[string]any{
			"browserContextId": bctxID,
			"cookies":          saved.Cookies,
		}, nil); err != nil {
			disposeOnErr()
			return "", err
		}
	}

	sharesFile, _ := h.stores.shares.Get()
	for _, sh := range sharesFile.Shares {
		if sh.ConversationID == convID {
			if err := h.copySiteCookiesToIsolated(ctx, br, bctxID, sh.Site); err != nil {
				disposeOnErr()
				return "", err
			}
		}
	}

	h.mu.Lock()
	if raced := h.isolatedCtxByCv[convID]; raced != "" && raced != bctxID {
		h.mu.Unlock()
		disposeOnErr()
		return raced, nil
	}
	h.isolatedCtxByCv[convID] = bctxID
	h.mu.Unlock()
	return bctxID, nil
}

func (h *Handler) snapshotContextCookies(ctx context.Context, br *cdp.Browser, bctxID string) ([]cdpCookieParam, error) {
	var cur struct {
		Cookies []cdpCookieParam `json:"cookies"`
	}
	if err := br.Call(ctx, "", "Storage.getCookies", map[string]any{
		"browserContextId": bctxID,
	}, &cur); err != nil {
		return nil, err
	}
	return slices.Clone(cur.Cookies), nil
}

func (h *Handler) restoreContextCookies(br *cdp.Browser, bctxID string, prev []cdpCookieParam) {
	if br == nil || bctxID == "" {
		return
	}
	rbCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = br.Call(rbCtx, "", "Storage.clearCookies", map[string]any{
		"browserContextId": bctxID,
	}, nil)
	if len(prev) > 0 {
		_ = br.Call(rbCtx, "", "Storage.setCookies", map[string]any{
			"browserContextId": bctxID,
			"cookies":          prev,
		}, nil)
	}
}

func (h *Handler) copySiteCookiesToIsolated(ctx context.Context, br *cdp.Browser, bctxID string, site string) error {
	var personal struct {
		Cookies []cdpCookieParam `json:"cookies"`
	}
	if err := br.Call(ctx, "", "Storage.getCookies", map[string]any{}, &personal); err != nil {
		return err
	}
	var matched []cdpCookieParam
	for _, c := range personal.Cookies {
		if cookieMatchesSite(c.Domain, site) {
			matched = append(matched, c)
		}
	}
	if len(matched) > 0 {
		if err := br.Call(ctx, "", "Storage.setCookies", map[string]any{
			"browserContextId": bctxID,
			"cookies":          matched,
		}, nil); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) writePersistedCookies(conversationID string, cookies []cdpCookieParam) error {
	convID := strings.TrimSpace(conversationID)
	if convID == "" {
		return connect.NewError(connect.CodeInvalidArgument, errors.New("conversation_id is required"))
	}
	cookiePath := h.stores.contextCookiePath(convID)
	st, err := config.LoadStore(cookiePath, persistedContextCookies{})
	if err != nil {
		return err
	}
	_, _, err = st.Update(0, func(_ persistedContextCookies) (persistedContextCookies, error) {
		return persistedContextCookies{Cookies: slices.Clone(cookies)}, nil
	})
	return err
}

func (h *Handler) persistIsolatedCookies(ctx context.Context, br *cdp.Browser, conversationID string, bctxID string) error {
	convID := strings.TrimSpace(conversationID)
	if convID == "" {
		return connect.NewError(connect.CodeInvalidArgument, errors.New("conversation_id is required"))
	}
	if bctxID == "" || br == nil {
		return nil
	}
	cur, err := h.snapshotContextCookies(ctx, br, bctxID)
	if err != nil {
		return err
	}
	return h.writePersistedCookies(convID, cur)
}

func (h *Handler) reloadMatchingIsolatedPages(ctx context.Context, br *cdp.Browser, convID string, site string) error {
	h.mu.RLock()
	var pages []*pageSession
	for _, ps := range h.pages {
		pages = append(pages, ps)
	}
	h.mu.RUnlock()
	// Every page browsing with this data: the owner's and its sub-agents' (browsing_owner.go).
	var sids []string
	for _, ps := range pages {
		ps.mu.Lock()
		pageConv := ps.conversationID
		ps.mu.Unlock()
		if h.browsingOwner(ctx, pageConv) != convID {
			continue
		}
		ps.mu.Lock()
		if ps.profile == browserv1.BrowserProfileMode_BROWSER_PROFILE_MODE_ISOLATED &&
			!ps.crashed &&
			ps.sessionID != "" &&
			siteOfURL(ps.url) == site {
			sids = append(sids, ps.sessionID)
		}
		ps.mu.Unlock()
	}
	for _, sid := range sids {
		if err := br.Call(ctx, sid, "Page.reload", map[string]any{}, nil); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) grantShareInternal(
	ctx context.Context,
	convID string,
	site string,
	via string,
) (*browserv1.BrowserShareInfo, []*browserv1.BrowserShareInfo, error) {
	convID = strings.TrimSpace(convID)
	site = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(site), "www."))
	if convID == "" || site == "" {
		return nil, nil, connect.NewError(connect.CodeInvalidArgument, errors.New("conversation_id and site are required"))
	}
	if via == "" {
		via = "user"
	}

	h.mu.RLock()
	br := h.browser
	bctxID := h.isolatedCtxByCv[convID]
	h.mu.RUnlock()

	var prevCookies []cdpCookieParam
	if br != nil && bctxID != "" {
		snap, err := h.snapshotContextCookies(ctx, br, bctxID)
		if err != nil {
			return nil, nil, err
		}
		prevCookies = snap

		if err := h.copySiteCookiesToIsolated(ctx, br, bctxID, site); err != nil {
			h.restoreContextCookies(br, bctxID, prevCookies)
			return nil, nil, err
		}
		if err := h.persistIsolatedCookies(ctx, br, convID, bctxID); err != nil {
			h.restoreContextCookies(br, bctxID, prevCookies)
			return nil, nil, err
		}
	}

	var created persistedShare
	nextFile, _, err := h.stores.shares.Update(0, func(cur persistedSharesFile) (persistedSharesFile, error) {
		for _, s := range cur.Shares {
			if s.ConversationID == convID && s.Site == site {
				created = s
				return cur, nil
			}
		}
		h.mu.Lock()
		h.shareSeq++
		id := fmt.Sprintf("share-%d-%d", time.Now().UnixMilli(), h.shareSeq)
		h.mu.Unlock()
		created = persistedShare{
			ID:              id,
			ConversationID:  convID,
			Site:            site,
			GrantedAtUnixMs: time.Now().UnixMilli(),
			Via:             via,
		}
		cur.Shares = append(cur.Shares, created)
		return cur, nil
	})
	if err != nil {
		if br != nil && bctxID != "" {
			h.restoreContextCookies(br, bctxID, prevCookies)
			_ = h.writePersistedCookies(convID, prevCookies)
		}
		return nil, nil, err
	}

	if br != nil && bctxID != "" {
		if err := h.reloadMatchingIsolatedPages(ctx, br, convID, site); err != nil {
			return nil, nil, err
		}
	}

	all := protoShares(nextFile.Shares)
	single := &browserv1.BrowserShareInfo{
		Id:              created.ID,
		ConversationId:  created.ConversationID,
		Site:            created.Site,
		GrantedAtUnixMs: created.GrantedAtUnixMs,
		Via:             created.Via,
	}
	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind:   browserv1.BrowserEventKind_BROWSER_EVENT_KIND_SHARES_UPDATED,
		Shares: all,
	})
	return single, all, nil
}

func (h *Handler) GrantBrowserShare(
	ctx context.Context,
	req *connect.Request[browserv1.GrantBrowserShareRequest],
) (*connect.Response[browserv1.GrantBrowserShareResponse], error) {
	convID := strings.TrimSpace(req.Msg.GetConversationId())
	site := strings.TrimSpace(req.Msg.GetSite())
	if convID == "" || site == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("conversation_id and site are required"))
	}
	// Shared with the owner of the conversation's browsing data: a sub-agent's family shares its logins.
	sh, all, err := h.grantShareInternal(ctx, h.browsingOwner(ctx, convID), site, req.Msg.GetVia())
	if err != nil {
		return nil, toConnectError(err)
	}
	return connect.NewResponse(&browserv1.GrantBrowserShareResponse{
		Share:  sh,
		Shares: all,
	}), nil
}

func (h *Handler) RevokeBrowserShare(
	ctx context.Context,
	req *connect.Request[browserv1.RevokeBrowserShareRequest],
) (*connect.Response[browserv1.RevokeBrowserShareResponse], error) {
	shareID := strings.TrimSpace(req.Msg.GetShareId())
	if shareID == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("share_id is required"))
	}

	curShares, _ := h.stores.shares.Get()
	var target *persistedShare
	for _, s := range curShares.Shares {
		if s.ID == shareID {
			cp := s
			target = &cp
			break
		}
	}

	if target == nil {
		all := protoShares(curShares.Shares)
		return connect.NewResponse(&browserv1.RevokeBrowserShareResponse{Shares: all}), nil
	}

	h.mu.RLock()
	br := h.browser
	bctxID := h.isolatedCtxByCv[target.ConversationID]
	h.mu.RUnlock()

	var prevCookies []cdpCookieParam
	if br != nil && bctxID != "" {
		snap, err := h.snapshotContextCookies(ctx, br, bctxID)
		if err != nil {
			return nil, toConnectError(err)
		}
		prevCookies = snap

		kept := make([]cdpCookieParam, 0, len(prevCookies))
		for _, c := range prevCookies {
			if !cookieMatchesSite(c.Domain, target.Site) {
				kept = append(kept, c)
			}
		}
		if err := br.Call(ctx, "", "Storage.clearCookies", map[string]any{
			"browserContextId": bctxID,
		}, nil); err != nil {
			return nil, toConnectError(err)
		}
		if len(kept) > 0 {
			if err := br.Call(ctx, "", "Storage.setCookies", map[string]any{
				"browserContextId": bctxID,
				"cookies":          kept,
			}, nil); err != nil {
				h.restoreContextCookies(br, bctxID, prevCookies)
				return nil, toConnectError(err)
			}
		}
		if err := h.persistIsolatedCookies(ctx, br, target.ConversationID, bctxID); err != nil {
			h.restoreContextCookies(br, bctxID, prevCookies)
			return nil, toConnectError(err)
		}
	} else {
		cookiePath := h.stores.contextCookiePath(target.ConversationID)
		st, err := config.LoadStore(cookiePath, persistedContextCookies{})
		if err != nil {
			return nil, toConnectError(err)
		}
		saved, _ := st.Get()
		prevCookies = slices.Clone(saved.Cookies)
		if _, _, err := st.Update(0, func(cc persistedContextCookies) (persistedContextCookies, error) {
			cc.Cookies = slices.DeleteFunc(cc.Cookies, func(c cdpCookieParam) bool {
				return cookieMatchesSite(c.Domain, target.Site)
			})
			return cc, nil
		}); err != nil {
			return nil, toConnectError(err)
		}
	}

	nextFile, _, err := h.stores.shares.Update(0, func(cur persistedSharesFile) (persistedSharesFile, error) {
		idx := slices.IndexFunc(cur.Shares, func(s persistedShare) bool { return s.ID == shareID })
		if idx >= 0 {
			cur.Shares = slices.Delete(cur.Shares, idx, idx+1)
		}
		return cur, nil
	})
	if err != nil {
		if br != nil && bctxID != "" {
			h.restoreContextCookies(br, bctxID, prevCookies)
		}
		_ = h.writePersistedCookies(target.ConversationID, prevCookies)
		return nil, toConnectError(err)
	}

	if br != nil && bctxID != "" {
		if err := h.reloadMatchingIsolatedPages(ctx, br, target.ConversationID, target.Site); err != nil {
			return nil, toConnectError(err)
		}
	}

	h.emitAgentNotice(
		target.ConversationID,
		fmt.Sprintf("用户取消了 %s 的登录状态共享", target.Site),
		fmt.Sprintf("用户取消了把 %s 的登录状态共享给你：你浏览数据里这个网站的登录状态已经删掉，开着的网页重新载入了。还要用的话再问用户（共享登录状态工具）。", target.Site),
		fmt.Sprintf("The user stopped sharing their %s login with you: it was removed from your browsing data and your pages on that site were reloaded. Ask again with vantaloom_browser_request_login if you still need it.", target.Site),
	)

	all := protoShares(nextFile.Shares)
	h.broadcast(&browserv1.StreamBrowserEventsResponse{
		Kind:   browserv1.BrowserEventKind_BROWSER_EVENT_KIND_SHARES_UPDATED,
		Shares: all,
	})
	return connect.NewResponse(&browserv1.RevokeBrowserShareResponse{Shares: all}), nil
}
