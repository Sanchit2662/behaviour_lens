package main

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"time"

	"behaviourlens/internal/models"
)

var severityRank = map[string]int{
	models.SeverityLow:    1,
	models.SeverityMedium: 2,
	models.SeverityHigh:   3,
}

type webhookDispatcher struct {
	url         string
	minSeverity int
	isSlack     bool
	client      *http.Client
}

// newWebhookDispatcher returns nil when url is empty (webhook disabled).
// minSeverity is one of "low", "medium", "high" (default "high").
func newWebhookDispatcher(url, minSeverity string) *webhookDispatcher {
	if url == "" {
		return nil
	}
	min := severityRank[minSeverity]
	if min == 0 {
		min = severityRank[models.SeverityHigh]
	}
	return &webhookDispatcher{
		url:         url,
		minSeverity: min,
		isSlack:     strings.Contains(url, "hooks.slack.com"),
		client:      &http.Client{Timeout: 10 * time.Second},
	}
}

// dispatch fires the webhook asynchronously. No-op if severity is below threshold.
func (d *webhookDispatcher) dispatch(p models.Pattern) {
	if severityRank[p.Severity] < d.minSeverity {
		return
	}
	go func() {
		var body []byte
		var err error

		if d.isSlack {
			body, err = d.slackPayload(p)
		} else {
			body, err = d.genericPayload(p)
		}
		if err != nil {
			log.Printf("webhook: marshal payload: %v", err)
			return
		}

		req, err := http.NewRequest(http.MethodPost, d.url, bytes.NewReader(body))
		if err != nil {
			log.Printf("webhook: build request: %v", err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "BehaviourLens/0.1")

		resp, err := d.client.Do(req)
		if err != nil {
			log.Printf("webhook: send failed: %v", err)
			return
		}
		resp.Body.Close()
		log.Printf("webhook: fired — pattern=%s severity=%s status=%d", p.PatternID, p.Severity, resp.StatusCode)
	}()
}

// genericPayload wraps the pattern in a standard envelope.
// Works with any HTTP endpoint, Zapier, Make, n8n, etc.
func (d *webhookDispatcher) genericPayload(p models.Pattern) ([]byte, error) {
	return json.Marshal(map[string]any{
		"event":     "pattern_detected",
		"pattern":   p,
		"timestamp": time.Now().UTC().Format(time.RFC3339),
		"source":    "behaviourlens",
	})
}

// slackPayload formats the pattern as a Slack Block Kit message.
func (d *webhookDispatcher) slackPayload(p models.Pattern) ([]byte, error) {
	severityEmoji := map[string]string{
		models.SeverityHigh:   "🔴",
		models.SeverityMedium: "🟡",
		models.SeverityLow:    "🟢",
	}
	typeLabel := map[string]string{
		models.PatternHesitation:     "Hesitation",
		models.PatternNavigationLoop: "Navigation Loop",
		models.PatternAbandonment:    "Abandonment",
	}
	emoji := severityEmoji[p.Severity]
	label := typeLabel[p.Type]

	return json.Marshal(map[string]any{
		"blocks": []map[string]any{
			{
				"type": "header",
				"text": map[string]string{
					"type": "plain_text",
					"text": emoji + " BehaviourLens — " + label + " detected",
				},
			},
			{
				"type": "section",
				"fields": []map[string]string{
					{"type": "mrkdwn", "text": "*User*\n`" + p.UserID + "`"},
					{"type": "mrkdwn", "text": "*Page*\n`" + p.Page + "`"},
					{"type": "mrkdwn", "text": "*Severity*\n" + p.Severity},
					{"type": "mrkdwn", "text": "*Type*\n" + label},
				},
			},
			{
				"type": "section",
				"text": map[string]string{
					"type": "mrkdwn",
					"text": "*Explanation*\n" + p.Explanation,
				},
			},
		},
	})
}
