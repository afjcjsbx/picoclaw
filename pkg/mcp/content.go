//go:build !no_mcp

package mcp

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxListedResources = 200
	maxListedTemplates = 200
)

// acquirePinned returns the server connection with one call pin held and one
// manager wait-group slot registered. The caller must defer m.wg.Done() and
// release the returned connection (reassigned by ensureStarted) exactly once.
func (m *Manager) acquirePinned(serverName string) (*ServerConnection, error) {
	if m.closed.Load() {
		return nil, fmt.Errorf("manager is closed")
	}
	m.mu.RLock()
	if m.closed.Load() {
		m.mu.RUnlock()
		return nil, fmt.Errorf("manager is closed")
	}
	conn, ok := m.servers[serverName]
	if ok {
		m.wg.Add(1)
		conn.inflight.Add(1)
	}
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("server %s not found", serverName)
	}
	return conn, nil
}

// GetPrompt fetches one prompt's content from a server, starting a lazy
// stdio server when needed. Prompt content is never cached.
func (m *Manager) GetPrompt(
	ctx context.Context,
	serverName, promptName string,
	arguments map[string]string,
) (*mcp.GetPromptResult, error) {
	promptName = strings.TrimSpace(promptName)
	if promptName == "" {
		return nil, fmt.Errorf("prompt name is required")
	}
	conn, err := m.acquirePinned(serverName)
	if err != nil {
		return nil, err
	}
	defer m.wg.Done()
	defer func() { conn.release() }()

	if conn, err = m.ensureStarted(ctx, serverName, conn); err != nil {
		return nil, err
	}
	if validateErr := validatePromptArguments(conn, promptName, arguments); validateErr != nil {
		return nil, validateErr
	}
	endCall := conn.elicitation.begin(ctx)
	defer endCall()
	result, err := conn.Session.GetPrompt(ctx, &mcp.GetPromptParams{
		Name:      promptName,
		Arguments: arguments,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to get prompt: %w", err)
	}
	return result, nil
}

// validatePromptArguments checks the cached prompt metadata for required
// arguments so an incomplete invocation fails with a clear message.
func validatePromptArguments(conn *ServerConnection, promptName string, arguments map[string]string) error {
	if conn == nil {
		return nil
	}
	for _, prompt := range conn.Prompts {
		if prompt == nil || prompt.Name != promptName {
			continue
		}
		var missing []string
		for _, arg := range prompt.Arguments {
			if arg != nil && arg.Required {
				if _, ok := arguments[arg.Name]; !ok {
					missing = append(missing, arg.Name)
				}
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("missing required prompt argument(s): %s", strings.Join(missing, ", "))
		}
		return nil
	}
	return nil
}

// ListResources fetches the resources and resource templates exposed by one
// server. It starts a lazy server on first use.
func (m *Manager) ListResources(
	ctx context.Context,
	serverName string,
) ([]*mcp.Resource, []*mcp.ResourceTemplate, error) {
	conn, err := m.acquirePinned(serverName)
	if err != nil {
		return nil, nil, err
	}
	defer m.wg.Done()
	defer func() { conn.release() }()

	if conn, err = m.ensureStarted(ctx, serverName, conn); err != nil {
		return nil, nil, err
	}
	if !connectionSupportsResources(conn) {
		return nil, nil, fmt.Errorf("MCP server %s does not advertise resources", serverName)
	}
	endCall := conn.elicitation.begin(ctx)
	defer endCall()

	var resources []*mcp.Resource
	for resource, iterErr := range conn.Session.Resources(ctx, nil) {
		if iterErr != nil {
			return nil, nil, fmt.Errorf("failed to list resources: %w", iterErr)
		}
		if resource == nil || strings.TrimSpace(resource.URI) == "" {
			continue
		}
		resources = append(resources, resource)
		if len(resources) >= maxListedResources {
			break
		}
	}
	var templates []*mcp.ResourceTemplate
	for template, iterErr := range conn.Session.ResourceTemplates(ctx, nil) {
		if iterErr != nil {
			// Some servers implement resources/list without templates/list;
			// keep the concrete resources instead of failing the call.
			break
		}
		if template == nil || strings.TrimSpace(template.URITemplate) == "" {
			continue
		}
		templates = append(templates, template)
		if len(templates) >= maxListedTemplates {
			break
		}
	}
	return resources, templates, nil
}

// ReadResource reads one resource URI from a server.
func (m *Manager) ReadResource(
	ctx context.Context,
	serverName, uri string,
) (*mcp.ReadResourceResult, error) {
	uri = strings.TrimSpace(uri)
	if uri == "" {
		return nil, fmt.Errorf("resource uri is required")
	}
	conn, err := m.acquirePinned(serverName)
	if err != nil {
		return nil, err
	}
	defer m.wg.Done()
	defer func() { conn.release() }()

	if conn, err = m.ensureStarted(ctx, serverName, conn); err != nil {
		return nil, err
	}
	if !connectionSupportsResources(conn) {
		return nil, fmt.Errorf("MCP server %s does not advertise resources", serverName)
	}
	endCall := conn.elicitation.begin(ctx)
	defer endCall()
	result, err := conn.Session.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		return nil, fmt.Errorf("failed to read resource: %w", err)
	}
	return result, nil
}

// ResourceCapableServers returns the sorted names of connected servers (or
// cached lazy placeholders) that advertise resources.
func (m *Manager) ResourceCapableServers() []string {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	names := make([]string, 0, len(m.servers))
	for name, conn := range m.servers {
		if connectionSupportsResources(conn) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func connectionSupportsResources(conn *ServerConnection) bool {
	if conn == nil {
		return false
	}
	if conn.ResourcesSupported {
		return true
	}
	if conn.Session == nil {
		return false
	}
	init := conn.Session.InitializeResult()
	return init != nil && init.Capabilities != nil && init.Capabilities.Resources != nil
}
