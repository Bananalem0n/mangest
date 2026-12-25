package webhooks

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// StandardCounts are the stored outcomes included in a standard.changed notice.
type StandardCounts struct {
	NotMet      int `json:"not_met"`
	CheckFailed int `json:"check_failed"`
	Unknown     int `json:"unknown"`
}

// NotifyStandardChangedAsync sends one notice to every enabled project webhook.
func (s *Service) NotifyStandardChangedAsync(project, task int64, c StandardCounts, servers int) {
	if s.creds == nil || !s.track() {
		return
	}
	go func() {
		defer s.wg.Done()
		hooks, err := s.List(s.quit, project)
		if err != nil {
			return
		}
		link := fmt.Sprintf("%s/projects/%d/standards/%d", strings.TrimRight(s.publicURL, "/"), project, task)
		for _, wh := range hooks {
			if !wh.Enabled || !s.track() {
				continue
			}
			go func(wh Webhook) {
				defer s.wg.Done()
				s.deliverEach(s.quit, wh, func(ctx context.Context, wh Webhook, delivery string, n int) bool {
					body, err := standardChangedBody(wh.Kind, c, servers, link)
					var code *int
					msg := ""
					if err != nil {
						msg = "mangest could not write the webhook's body."
					} else {
						code, msg = s.send(ctx, wh, "standard.changed", body, delivery)
					}
					s.recordAttempt(wh.ID, s.now().UTC().Truncate(time.Second), 0, delivery, n, code, msg)
					return msg == ""
				})
			}(wh)
		}
	}()
}

func standardChangedBody(kind string, c StandardCounts, servers int, link string) ([]byte, error) {
	if kind == KindSlack || kind == KindTeams {
		serverWord := "servers"
		if servers == 1 {
			serverWord = "server"
		}
		settingWord := "settings"
		if c.NotMet == 1 {
			settingWord = "setting"
		}
		return json.Marshal(map[string]string{"text": fmt.Sprintf("mangest: a check found changes on %d %s: %d %s not met, %d could not be read, %d not judged. %s", servers, serverWord, c.NotMet, settingWord, c.CheckFailed, c.Unknown, link)})
	}
	return json.Marshal(struct {
		Event   string         `json:"event"`
		Counts  StandardCounts `json:"counts"`
		Servers int            `json:"servers_changed"`
		Link    string         `json:"link"`
	}{"standard.changed", c, servers, link})
}
