package service

import (
	"context"
	"strings"
	"time"

	"connectrpc.com/connect"

	commonv1 "vantaloom.dev/proto/gen/vantaloom/common/v1"
	conversationsv1 "vantaloom.dev/proto/gen/vantaloom/plugins/conversations/v1"
	"vantaloom.dev/sdk/go/node"
)

// A sub-agent inherits everything from the conversation that dispatched it (G8, user decision 2026-12-11), the browser
// included: it browses with the same isolated browsing data — cookies, and the logins the user shared — as its caller.
// The owner of a conversation's browsing data is the top of its sub-agent chain; pages and tabs stay per conversation.
// The chain never changes, so the answer is kept.

const maxSubagentDepth = 8

func (h *Handler) conversationCallerRoute(ctx context.Context) (context.Context, string) {
	selfID := h.env.EffectiveNodeID()
	callerNode := browserCallerNodeFrom(ctx)
	if callerNode != "" && !node.IsLocal(callerNode, selfID) {
		norm := node.NormalizeID(callerNode)
		return node.WithTargetNode(ctx, norm), norm
	}
	return ctx, "local"
}

func browserConvCacheKey(targetNode, convID string) string {
	if targetNode == "" || targetNode == "local" {
		return convID
	}
	return targetNode + "::" + convID
}

// browsingOwner is the conversation whose browsing data convID uses (itself unless it is a sub-agent).
func (h *Handler) browsingOwner(ctx context.Context, convID string) string {
	convID = strings.TrimSpace(convID)
	if convID == "" || h.convClient == nil {
		return convID
	}
	routeCtx, targetNode := h.conversationCallerRoute(ctx)
	cacheKey := browserConvCacheKey(targetNode, convID)
	if v, ok := h.browsingOwners.Load(cacheKey); ok {
		return v.(string)
	}
	owner := convID
	for i := 0; i < maxSubagentDepth; i++ {
		gCtx, cancel := context.WithTimeout(routeCtx, 3*time.Second)
		res, err := h.convClient.GetConversation(gCtx, connect.NewRequest(&conversationsv1.GetConversationRequest{
			Target:         &commonv1.NodeTarget{NodeId: targetNode},
			ConversationId: owner,
		}))
		cancel()
		if err != nil {
			return owner // not known (yet): its own data; not kept, asked again next time
		}
		parent := strings.TrimSpace(res.Msg.GetConversation().GetParentConversationId())
		if parent == "" {
			break
		}
		owner = parent
	}
	h.browsingOwners.Store(cacheKey, owner)
	return owner
}
