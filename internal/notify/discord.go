// Package notify sends Shrinkarr's Discord messages.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	Good = 0x22C55E
	Warn = 0xF59E0B
	Info = 0x2FBFAE
)

var client = &http.Client{Timeout: 10 * time.Second}

// ValidWebhook only accepts Discord's own addresses.
func ValidWebhook(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && (u.Host == "discord.com" || u.Host == "discordapp.com" || strings.HasSuffix(u.Host, ".discord.com")) && strings.HasPrefix(u.Path, "/api/webhooks/")
}

func Discord(ctx context.Context, webhook, title, text string, colour int) error {
	b, _ := json.Marshal(map[string]any{"username": "Shrinkarr", "allowed_mentions": map[string]any{"parse": []string{}}, "embeds": []any{map[string]any{
		"title": title, "description": text, "color": colour, "footer": map[string]any{"text": "Shrinkarr · Same show, less space."}, "timestamp": time.Now().UTC().Format(time.RFC3339)}}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, webhook, bytes.NewReader(b))
	if err != nil {
		return errors.New("that webhook address isn't valid")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("couldn't reach Discord")
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 || resp.StatusCode == 404 {
		return errors.New("Discord says that webhook doesn't exist: copy it again from the channel's Integrations settings")
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("Discord answered %d", resp.StatusCode)
	}
	return nil
}
