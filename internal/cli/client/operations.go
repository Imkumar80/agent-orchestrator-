package client

import (
	"context"
	"github.com/Imkumar80/agent-orchestrator-/internal/domain"
	"github.com/Imkumar80/agent-orchestrator-/internal/providers/readiness"
	"github.com/Imkumar80/agent-orchestrator-/internal/workspace"
	"net/http"
	"net/url"
	"time"
)

func (c *Client) Diagnostics(ctx context.Context, probe bool) (readiness.Report, error) {
	copyClient := *c
	transport := c.http.Transport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 2 * time.Minute
	defer transport.CloseIdleConnections()
	copyClient.http = &http.Client{Transport: transport}
	c = &copyClient
	var v readiness.Report
	method, path := "GET", "/api/v1/diagnostics"
	if probe {
		method, path = "POST", "/api/v1/diagnostics/probe"
	}
	err := c.send(ctx, c.slow, method, path, nil, &v)
	return v, err
}
func (c *Client) InspectWorkspace(ctx context.Context, path string) (workspace.Result, error) {
	var v workspace.Result
	err := c.request(ctx, "GET", "/api/v1/workspace?path="+url.QueryEscape(path), nil, &v)
	return v, err
}
func (c *Client) TestModel(ctx context.Context, name domain.AgentProvider, work string) (TaskResponse, error) {
	var v TaskResponse
	err := c.send(ctx, c.slow, "POST", "/api/v1/diagnostics/model-test", map[string]any{"provider": name, "workspace": work, "confirm_cost": true}, &v)
	return v, err
}
func (c *Client) RecordModelTest(ctx context.Context, id domain.SessionID) (bool, error) {
	var v struct {
		Verified bool `json:"verified"`
	}
	err := c.request(ctx, "POST", "/api/v1/diagnostics/model-test/"+url.PathEscape(string(id))+"/confirm", nil, &v)
	return v.Verified, err
}
