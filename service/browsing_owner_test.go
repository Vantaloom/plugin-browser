package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect"

	conversationsv1 "vantaloom.dev/proto/gen/vantaloom/plugins/conversations/v1"
	"vantaloom.dev/proto/gen/vantaloom/plugins/conversations/v1/conversationsv1connect"
)

type parentsConvStore struct {
	conversationsv1connect.UnimplementedConversationsServiceHandler
	parents map[string]string
}

func (p parentsConvStore) GetConversation(_ context.Context, req *connect.Request[conversationsv1.GetConversationRequest]) (*connect.Response[conversationsv1.GetConversationResponse], error) {
	id := req.Msg.GetConversationId()
	return connect.NewResponse(&conversationsv1.GetConversationResponse{
		Conversation: &conversationsv1.ConversationItem{Id: id, ParentConversationId: p.parents[id]},
	}), nil
}

// G8: a sub-agent browses with its caller's data — the owner is the top of the chain; a top conversation owns its own.
func TestSubagentBrowsesWithItsCallersData(t *testing.T) {
	mux := http.NewServeMux()
	path, handler := conversationsv1connect.NewConversationsServiceHandler(parentsConvStore{parents: map[string]string{
		"c-child": "c-top", "c-grandchild": "c-child",
	}})
	mux.Handle(path, handler)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	h := &Handler{convClient: conversationsv1connect.NewConversationsServiceClient(srv.Client(), srv.URL)}
	for id, want := range map[string]string{"c-top": "c-top", "c-child": "c-top", "c-grandchild": "c-top"} {
		if got := h.browsingOwner(context.Background(), id); got != want {
			t.Fatalf("%s: owner %s want %s", id, got, want)
		}
	}
	if (&Handler{}).browsingOwner(context.Background(), "c-child") != "c-child" {
		t.Fatal("without the conversations service a conversation owns its own data")
	}
}
