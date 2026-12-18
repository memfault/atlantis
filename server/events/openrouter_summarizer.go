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
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/logging"
)

const (
	openRouterURL             = "https://openrouter.ai/api/v1/chat/completions"
	openRouterAPIKeyEnv       = "OPENROUTER_API_KEY" //nolint:gosec // Env var name, not a credential.
	openRouterSystemPromptEnv = "OPENROUTER_TERRAFORM_PLAN_SUMMARIZER_SYSTEM_PROMPT"
	openRouterModelEnv        = "OPENROUTER_TERRAFORM_PLAN_SUMMARIZER_MODEL"
	openRouterTimeout         = 60 * time.Second
	summarizerSourceURL       = "https://github.com/memfault/atlantis/blob/main/server/events/openrouter_summarizer.go"
	pullBodyMax               = 4000
	pullDiffMax               = 60000
	defaultModel              = "anthropic/claude-opus-5.5"
	defaultSystemPrompt       = `You summarize a Terraform plan so an operator can confirm at a glance what "atlantis apply" will do. The PR comment already shows the full plan, counts, locks and failures, so do not repeat counts or totals.

The input may start with the pull request: its title, description and diff. Then come the plans: a status block, then one plan per project under a "## <project dir>" heading. The dir names the environment.

Reply with bullets only, usually 1 to 4. Each bullet is one line of at most 15 words, shaped "<Verb> <what> (<scope>)":
- Verb: the plan's action - Create, Update, Replace, Destroy, Import, or Move.
- What: the resource kind in plain words, with a count when there are several. For an update, name the attributes that change, with short old -> new values when they fit: "max capacity 24 -> 12".
- Scope: the environments from the project dirs, named staging, demo, eu, and prod: "(staging)", "(demo, eu, prod)", "(all environments)".

Rules:
1. Report only what the plan does to resources. Never say why, what the change enables, or what a script, policy, query or check does. Do not write "so", "now", "instead of", or "to allow".
2. Group hard. Near-identical resources that change the same way are one bullet with a count. Resources that only follow another change (an ASG that takes a new launch template version, an attachment for a new policy, a record for a new instance) go in that change's bullet. The same change in several projects is one bullet with the combined scope.
3. Drop identifiers: IDs, ARNs, hashes, AMI IDs, versions, keys. Use a resource's name only when it is short and tells the operator which resource it is.
4. Every changed resource belongs to some bullet. Leave out projects with no changes, output-only changes, init output and provider versions.
5. Start a bullet with a warning sign emoji only for Destroy or Replace.
6. If the status block lists projects that were not planned, end with one bullet: "⚠️ {K} projects were not planned (locked or failed); this summary does not cover them."

Examples:
- Update 4 web-server launch templates (new user data) and their 4 ASGs (staging)
- Create replica-lag CloudWatch alarm on the read replica (prod)
- ⚠️ Destroy 13 at-max CloudWatch alarms and their SNS topic (prod)
- Update RDS proxy connection borrow timeout 120 -> 20 (all environments)

If the input has a pull request, check every planned change against it; otherwise skip this check. A change is explained when:
- the diff changes that resource, or a module, variable, file or script that feeds it,
- the description says to expect it, or
- it is a new AMI or image on an instance or launch template; we roll those outside PRs.

Put explained changes in the bullets above. Put each unexplained change only in a block after them: a blank line, the line "**⚠️ Not explained by this PR:**", then one bullet per change in the same "<Verb> <what> (<scope>)" shape. These are usually drift that apply would revert, or changes from another PR. Leave the block out when every change is explained, which is the common case. If every change is unexplained, the block is the whole reply.`
)

// PullContext is the pull request that the plan summary checks plans against.
type PullContext struct {
	Title string
	Body  string
	Diff  string
}

// PullDiffGetter gets a pull request's diff.
type PullDiffGetter interface {
	GetPullRequestDiff(logger logging.SimpleLogging, repo models.Repo, num int) (string, error)
}

// openRouterRequest represents the request payload for OpenRouter API
type openRouterRequest struct {
	Model    string              `json:"model"`
	Messages []openRouterMessage `json:"messages"`
	Usage    openRouterUsageOpts `json:"usage"`
}

// openRouterUsageOpts asks OpenRouter to report the call's usage and cost
type openRouterUsageOpts struct {
	Include bool `json:"include"`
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
	Usage   *openRouterUsage   `json:"usage,omitempty"`
}

// openRouterUsage represents the usage OpenRouter reports for a call
type openRouterUsage struct {
	Cost float64 `json:"cost"`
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

// SummarizePlans returns an AI summary of the plan results, checked against
// the pull request, and the call's cost in USD (0 when OpenRouter reports
// none). It returns an empty string when no planned project has
// changes, when the API key is not set, or when the API call fails (it logs
// the error).
func SummarizePlans(results []command.ProjectResult, pull PullContext, logger logging.SimpleLogging) (string, float64) {
	input, ok := summaryInput(results, pull)
	if !ok {
		logger.Debug("no plan changes to summarize")
		return "", 0
	}

	apiKey := os.Getenv(openRouterAPIKeyEnv)
	if apiKey == "" {
		logger.Debug("OPENROUTER_API_KEY not set, skipping plan summarization")
		return "", 0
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
		Usage: openRouterUsageOpts{Include: true},
	}

	jsonData, err := json.Marshal(reqBody)
	if err != nil {
		logger.Warn("failed to marshal OpenRouter request: %s", err)
		return "", 0
	}

	// Create HTTP request
	req, err := http.NewRequest("POST", openRouterURL, bytes.NewBuffer(jsonData))
	if err != nil {
		logger.Warn("failed to create OpenRouter request: %s", err)
		return "", 0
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
		return "", 0
	}
	defer resp.Body.Close()

	// Read response body
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		logger.Warn("failed to read OpenRouter response: %s", err)
		return "", 0
	}

	// Check HTTP status
	if resp.StatusCode != http.StatusOK {
		logger.Warn("OpenRouter API returned status %d: %s", resp.StatusCode, string(body))
		return "", 0
	}

	// Parse response
	var openRouterResp openRouterResponse
	if err := json.Unmarshal(body, &openRouterResp); err != nil {
		logger.Warn("failed to parse OpenRouter response: %s", err)
		return "", 0
	}

	// Check for API errors
	if openRouterResp.Error != nil {
		logger.Warn("OpenRouter API error: %s (type: %s)", openRouterResp.Error.Message, openRouterResp.Error.Type)
		return "", 0
	}

	// Extract summary from response
	if len(openRouterResp.Choices) == 0 {
		logger.Warn("OpenRouter response contained no choices")
		return "", 0
	}

	summary := strings.TrimSpace(openRouterResp.Choices[0].Message.Content)
	if summary == "" {
		logger.Warn("OpenRouter returned empty summary")
		return "", 0
	}

	logger.Debug("successfully received summary from OpenRouter")
	cost := 0.0
	if openRouterResp.Usage != nil {
		cost = openRouterResp.Usage.Cost
	}
	return summary, cost
}

// summaryInput returns the summarizer input for the plan results: the pull
// request, then a status block that lists the projects without a plan, then
// each plan under its project dir. It leaves out the pull request when its
// diff is missing or too large. It returns false when no planned project has
// changes.
func summaryInput(results []command.ProjectResult, pull PullContext) (string, bool) {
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
	input := fmt.Sprintf("Status: %d projects planned. Not planned (locked or failed): %s\n\n%s",
		len(plans), status, strings.Join(plans, "\n\n"))
	if pull.Diff == "" || len(pull.Diff) > pullDiffMax {
		return input, true
	}
	body := pull.Body
	if len(body) > pullBodyMax {
		body = strings.ToValidUTF8(body[:pullBodyMax], "")
	}
	return fmt.Sprintf("# Pull request\n\nTitle: %s\n\nDescription:\n%s\n\nDiff:\n%s\n\n# Plans\n\n%s",
		pull.Title, body, pull.Diff, input), true
}

// formatSummary returns the PR comment section for a plan summary: the summary,
// then a footer that links the summarizer's code and gives the call's cost.
func formatSummary(summary string, cost float64) string {
	footer := fmt.Sprintf("Summary by nRF Cloud's custom [openrouter_summarizer.go](%s).", summarizerSourceURL)
	if cost >= 0.01 {
		footer += fmt.Sprintf(" Run cost: $%.2f.", cost)
	} else if cost > 0 {
		footer += " Run cost: under $0.01."
	}
	return fmt.Sprintf("### Plan Summary\n\n%s\n\n<sub><i>%s</i></sub>", summary, footer)
}
