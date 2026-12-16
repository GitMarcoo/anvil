package linear

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// client calls Linear's GraphQL API with one access token.
type client struct {
	http     *http.Client
	endpoint string
	token    string
}

type graphQLError struct {
	Message string `json:"message"`
}

func (c *client) do(ctx context.Context, query string, variables map[string]any, out any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("linear: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("linear: %w", err)
	}
	var decoded struct {
		Data   json.RawMessage `json:"data"`
		Errors []graphQLError  `json:"errors"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return fmt.Errorf("linear: status %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if len(decoded.Errors) > 0 {
		messages := make([]string, 0, len(decoded.Errors))
		for _, e := range decoded.Errors {
			messages = append(messages, e.Message)
		}
		return fmt.Errorf("linear: %s", strings.Join(messages, "; "))
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("linear: status %d", resp.StatusCode)
	}
	if out != nil {
		return json.Unmarshal(decoded.Data, out)
	}
	return nil
}

type viewerInfo struct {
	Viewer struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Email string `json:"email"`
	} `json:"viewer"`
	Organization struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		URLKey string `json:"urlKey"`
	} `json:"organization"`
}

func (c *client) viewer(ctx context.Context) (viewerInfo, error) {
	var out viewerInfo
	err := c.do(ctx, `query { viewer { id name email } organization { id name urlKey } }`, nil, &out)
	return out, err
}

// Activity content types and signals, from Linear's agent API.
const (
	activityThought     = "thought"
	activityElicitation = "elicitation"
	activityResponse    = "response"
	activityError       = "error"

	signalAuth = "auth"
	signalStop = "stop"
)

type activity struct {
	Type           string
	Body           string
	Ephemeral      bool
	Signal         string
	SignalMetadata map[string]any
}

func (c *client) createActivity(ctx context.Context, agentSessionID string, a activity) error {
	input := map[string]any{
		"agentSessionId": agentSessionID,
		"content":        map[string]any{"type": a.Type, "body": a.Body},
	}
	if a.Ephemeral {
		input["ephemeral"] = true
	}
	if a.Signal != "" {
		input["signal"] = a.Signal
	}
	if a.SignalMetadata != nil {
		input["signalMetadata"] = a.SignalMetadata
	}
	return c.do(ctx, `mutation($input: AgentActivityCreateInput!) { agentActivityCreate(input: $input) { success } }`, map[string]any{"input": input}, nil)
}

type externalURL struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

func (c *client) setExternalURLs(ctx context.Context, agentSessionID string, urls []externalURL) error {
	return c.do(ctx, `mutation($id: String!, $input: AgentSessionUpdateInput!) { agentSessionUpdate(id: $id, input: $input) { success } }`,
		map[string]any{"id": agentSessionID, "input": map[string]any{"externalUrls": urls}}, nil)
}

type workflowState struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Type     string  `json:"type"`
	Position float64 `json:"position"`
}

type issueInfo struct {
	ID          string        `json:"id"`
	Identifier  string        `json:"identifier"`
	Title       string        `json:"title"`
	URL         string        `json:"url"`
	BranchName  string        `json:"branchName"`
	Description string        `json:"description"`
	State       workflowState `json:"state"`
	Delegate    *struct {
		ID string `json:"id"`
	} `json:"delegate"`
	Team struct {
		ID     string `json:"id"`
		Key    string `json:"key"`
		Name   string `json:"name"`
		States struct {
			Nodes []workflowState `json:"nodes"`
		} `json:"states"`
	} `json:"team"`
}

func (c *client) issue(ctx context.Context, id string) (issueInfo, error) {
	var out struct {
		Issue issueInfo `json:"issue"`
	}
	err := c.do(ctx, `query($id: String!) { issue(id: $id) {
		id identifier title url branchName description
		state { id name type position }
		delegate { id }
		team { id key name states(filter: { type: { eq: "started" } }) { nodes { id name type position } } }
	} }`, map[string]any{"id": id}, &out)
	return out.Issue, err
}

func (c *client) updateIssue(ctx context.Context, id string, input map[string]any) error {
	return c.do(ctx, `mutation($id: String!, $input: IssueUpdateInput!) { issueUpdate(id: $id, input: $input) { success } }`,
		map[string]any{"id": id, "input": input}, nil)
}

type teamInfo struct {
	ID   string `json:"id"`
	Key  string `json:"key"`
	Name string `json:"name"`
}

func (c *client) teams(ctx context.Context) ([]teamInfo, error) {
	var out struct {
		Teams struct {
			Nodes []teamInfo `json:"nodes"`
		} `json:"teams"`
	}
	err := c.do(ctx, `query { teams(first: 250) { nodes { id key name } } }`, nil, &out)
	return out.Teams.Nodes, err
}
