package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"regression-farm/internal/store"
	"regression-farm/internal/store/storetest"
)

func seedNotification(t *testing.T, s *store.Store) {
	t.Helper()
	ctx := context.Background()
	id, _, _ := s.CreateRegression(ctx, store.NewRegression{Owner: "alice", Team: "team-a", Tier: "nightly", Type: "adhoc", Tests: []store.TestSpec{{Name: "t", Seed: 1}}})
	jobs, _ := s.ClaimDispatch(ctx, "", 1)
	if err := s.AddNotification(ctx, "alice", id, jobs[0].ID, "infra:oom"); err != nil {
		t.Fatal(err)
	}
}

func TestTickPostsWebhookAndMarksSentOnce(t *testing.T) {
	s := storetest.New(t)
	seedNotification(t, s)
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		got = append(got, m)
	}))
	defer srv.Close()
	n := &Notifier{St: s, WebhookURL: srv.URL}
	if err := n.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	n.Tick(context.Background())
	if len(got) != 1 || got[0]["cause"] != "infra:oom" || got[0]["owner"] != "alice" {
		t.Fatalf("webhook calls: %v", got)
	}
	if un, _ := s.UnsentNotifications(context.Background()); len(un) != 0 {
		t.Fatal("not marked sent")
	}
}

func TestFailedWebhookLeavesNotificationUnsentForRetry(t *testing.T) {
	s := storetest.New(t)
	seedNotification(t, s)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	defer srv.Close()
	n := &Notifier{St: s, WebhookURL: srv.URL}
	n.Tick(context.Background())
	if un, _ := s.UnsentNotifications(context.Background()); len(un) != 1 {
		t.Fatalf("unsent=%d", len(un))
	}
}

func TestNoWebhookStillLogsAndMarksSent(t *testing.T) {
	s := storetest.New(t)
	seedNotification(t, s)
	n := &Notifier{St: s}
	n.Tick(context.Background())
	if un, _ := s.UnsentNotifications(context.Background()); len(un) != 0 {
		t.Fatal("not marked sent")
	}
}
