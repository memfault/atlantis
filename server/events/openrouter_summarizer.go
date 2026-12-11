package events

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/logging"
)

const (
	openRouterURL             = "https://openrouter.ai/api/v1/chat/completions"
	openRouterAPIKeyEnv       = "OPENROUTER_API_KEY" //nolint:gosec // Env var name, not a credential.
	openRouterSystemPromptEnv = "OPENROUTER_TERRAFORM_PLAN_SUMMARIZER_SYSTEM_PROMPT"
	openRouterModelEnv        = "OPENROUTER_TERRAFORM_PLAN_SUMMARIZER_MODEL"
	openRouterTimeout         = 60 * time.Second
	defaultModel              = "anthropic/claude-opus-5.5"
	defaultSystemPrompt       = `You summarize Terraform plans for a senior engineer scanning a PR. The PR comment already shows per-project counts, totals, locks and failures, so do not repeat counts or totals. Give the gist at a glance: a few thematic bullets, never a flat list of every resource.

The input starts with a status block, then one plan per project under a "## <project dir>" heading. The dir usually names the environment.

Reply with bullets only:
1. Each bullet describes one logical change, NOT one resource. Collapse aggressively:
   - Many near-identical resources changing the same way become ONE bullet with a count: "7 listener rules created, one per project key". Never enumerate instances or print their IDs, keys, or priorities.
   - A coordinated change across several resource types for one purpose is ONE bullet.
   - The same change across projects is ONE bullet ending in its scope, from the project dirs: "(all environments)", "(staging + production)".
   - Keep unrelated changes as separate bullets.
2. Say WHAT changed in plain terms. Drop opaque identifiers - AMI IDs, hashes, ARNs, resource IDs, long version strings. Keep a value only when it is short and meaningful at a glance, like a capacity (10 -> 12), a port, or a count.
3. Stay complete: every changed resource belongs to some bullet.
4. Start a bullet with a warning sign emoji only for a destroy or replace, or a change that looks unrelated to the rest of the plan (likely drift). Do not mark in-place updates, new launch template versions, or moved/state-only changes.
5. If the status block lists projects that were not planned, end with one bullet: "⚠️ {K} projects were not planned (locked or failed); this summary does not cover them."
6. More than ~6 bullets means you are enumerating - group harder. Never mention projects with no changes, init output, provider versions, or backend config.`
)

// openRouterRequest represents the request payload for OpenRouter API
type openRouterRequest struct {
	Model    string              `json:"model"`
	Messages []openRouterMessage `json:"messages"`
}

// openRouterMessage represents a message in the chat completion request
type openRouterMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// openRouterResponse represents the response from OpenRouter API
type openRouterResponse struct {
	Choices []openRouterChoice `json:"choices"`
	Error   *openRouterError   `json:"error,omitempty"`
}

// openRouterChoice represents a choice in the response
type openRouterChoice struct {
	Message openRouterMessage `json:"message"`
}

// openRouterError represents an error from OpenRouter API
type openRouterError struct {
	Message string `json:"message"`
	Type    string `json:"type"`
}

// SummarizePlans returns an AI summary of the plan results. It returns an
// empty string when no planned project has changes, when the API key is not
// set, or when the API call fails (it logs the error).
func SummarizePlans(results []command.ProjectResult, logger logging.SimpleLogging) string {
	input, ok := summaryInput(results)
	if !ok {
		logger.Debug("no plan changes to summarize")
		return ""
	}

	apiKey := os.Getenv(openRouterAPIKeyEnv)
	if apiKey == "" {
		logger.Debug("OPENROUTER_API_KEY not set, skipping plan summarization")
		return ""
	}

	// Get system prompt from environment variable, with fallback to default
	systemPrompt := os.Getenv(openRouterSystemPromptEnv)
	if systemPrompt == "" {
		systemPrompt = defaultSystemPrompt
	}

	// Get model from environment variable, with fallback to default
	model := os.Getenv(openRouterModelEnv)
	if model == "" {
		model = defaultModel
	}

	// Prepare the request
	reqBody := openRouterRequest{
		Model: model,
		Messages: []openRouterMessage{
			{
				Role:    "system",
				Content: systemPrompt,
			},
			{
				Role:    "user",
				Content: input,
			},
		},
	}

	jsonData, err := json.Marshal(reqBody)
	if err != nil {
		logger.Warn("failed to marshal OpenRouter request: %s", err)
		return ""
	}

	// Create HTTP request
	req, err := http.NewRequest("POST", openRouterURL, bytes.NewBuffer(jsonData))
	if err != nil {
		logger.Warn("failed to create OpenRouter request: %s", err)
		return ""
	}

	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", apiKey))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("HTTP-Referer", "https://github.com/memfault/atlantis-openrouter-summarizer")

	// Create HTTP client with timeout
	client := &http.Client{
		Timeout: openRouterTimeout,
	}

	// Send request
	logger.Debug("sending plan to OpenRouter for summarization")
	resp, err := client.Do(req)
	if err != nil {
		logger.Warn("failed to send request to OpenRouter: %s", err)
		return ""
	}
	defer resp.Body.Close()

	// Read response body
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		logger.Warn("failed to read OpenRouter response: %s", err)
		return ""
	}

	// Check HTTP status
	if resp.StatusCode != http.StatusOK {
		logger.Warn("OpenRouter API returned status %d: %s", resp.StatusCode, string(body))
		return ""
	}

	// Parse response
	var openRouterResp openRouterResponse
	if err := json.Unmarshal(body, &openRouterResp); err != nil {
		logger.Warn("failed to parse OpenRouter response: %s", err)
		return ""
	}

	// Check for API errors
	if openRouterResp.Error != nil {
		logger.Warn("OpenRouter API error: %s (type: %s)", openRouterResp.Error.Message, openRouterResp.Error.Type)
		return ""
	}

	// Extract summary from response
	if len(openRouterResp.Choices) == 0 {
		logger.Warn("OpenRouter response contained no choices")
		return ""
	}

	summary := strings.TrimSpace(openRouterResp.Choices[0].Message.Content)
	if summary == "" {
		logger.Warn("OpenRouter returned empty summary")
		return ""
	}

	logger.Debug("successfully received summary from OpenRouter")
	return summary
}

// summaryInput returns the summarizer input for the plan results: a status
// block that lists the projects without a plan, then each plan under its
// project dir. It returns false when no planned project has changes.
func summaryInput(results []command.ProjectResult) (string, bool) {
	var plans, notPlanned []string
	hasChanges := false
	for _, result := range results {
		if result.PlanSuccess == nil {
			notPlanned = append(notPlanned, result.RepoRelDir)
			continue
		}
		if !result.PlanSuccess.NoChanges() {
			hasChanges = true
		}
		plans = append(plans, fmt.Sprintf("## %s\n\n%s", result.RepoRelDir, result.PlanSuccess.TerraformOutput))
	}
	if !hasChanges {
		return "", false
	}

	status := "none"
	if len(notPlanned) > 0 {
		status = strings.Join(notPlanned, ", ")
	}
	return fmt.Sprintf("Status: %d projects planned. Not planned (locked or failed): %s\n\n%s",
		len(plans), status, strings.Join(plans, "\n\n")), true
}
