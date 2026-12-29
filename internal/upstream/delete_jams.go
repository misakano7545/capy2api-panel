package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// DeleteJams deletes one or more Capy jams/threads in an org via
// POST /app/orgs/{org}/jams/delete and returns a map of jamId -> outcome.
func (c *Client) DeleteJams(ctx context.Context, jwt, orgID string, jamIDs []string) (map[string]string, error) {
	if orgID == "" {
		return nil, fmt.Errorf("org id required")
	}
	clean := make([]string, 0, len(jamIDs))
	for _, id := range jamIDs {
		if id = strings.TrimSpace(id); id != "" {
			clean = append(clean, id)
		}
	}
	if len(clean) == 0 {
		return map[string]string{}, nil
	}

	path := fmt.Sprintf("/orgs/%s/jams/delete", orgID)
	payload := map[string]any{
		"jamIds": clean,
	}
	st, body, err := c.do(ctx, http.MethodPost, path, jwt, payload)
	if err != nil {
		return nil, err
	}
	if st < 200 || st >= 300 {
		return nil, statusErr("POST "+path, st, body)
	}

	outcomes := make(map[string]string, len(clean))
	if len(bytes.TrimSpace(body)) == 0 {
		return outcomes, nil
	}
	var resp struct {
		Outcomes []struct {
			JamID   string `json:"jamId"`
			Outcome string `json:"outcome"`
		} `json:"outcomes"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("parse delete jams: %w", err)
	}
	for _, o := range resp.Outcomes {
		if o.JamID != "" {
			outcomes[o.JamID] = o.Outcome
		}
	}
	return outcomes, nil
}
