// Package notify delivers infra-exhaustion notifications: a log line always, a webhook if configured.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"time"

	"regression-farm/internal/store"
)

type Notifier struct {
	St         *store.Store
	WebhookURL string
}

func (n *Notifier) Tick(ctx context.Context) error {
	list, err := n.St.UnsentNotifications(ctx)
	if err != nil {
		return err
	}
	for _, x := range list {
		log.Printf("NOTIFY owner=%s regression=%s job=%s: infrastructure retries exhausted, cause=%s", x.Owner, x.RegressionID, x.JobID, x.Cause)
		if n.WebhookURL != "" {
			if err := n.post(x); err != nil {
				log.Printf("notify: webhook for %d: %v (will retry)", x.ID, err)
				continue
			}
		}
		if err := n.St.MarkNotificationSent(ctx, x.ID); err != nil {
			return err
		}
	}
	return nil
}

func (n *Notifier) post(x store.Notification) error {
	b, _ := json.Marshal(map[string]any{"owner": x.Owner, "regression_id": x.RegressionID, "job_id": x.JobID, "cause": x.Cause})
	c := &http.Client{Timeout: 5 * time.Second}
	resp, err := c.Post(n.WebhookURL, "application/json", bytes.NewReader(b))
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

func (n *Notifier) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		if err := n.Tick(ctx); err != nil {
			log.Printf("notify tick: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
