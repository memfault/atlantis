// Copyright 2025 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"errors"
	"strings"
	"testing"

	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/logging"
	. "github.com/runatlantis/atlantis/testing"
)

const (
	changedPlan   = "Terraform will perform the following actions:\n\nPlan: 0 to add, 1 to change, 0 to destroy."
	unchangedPlan = "No changes. Your infrastructure matches the configuration."
)

func planResult(dir, output string) command.ProjectResult {
	return command.ProjectResult{
		RepoRelDir: dir,
		ProjectCommandOutput: command.ProjectCommandOutput{
			PlanSuccess: &models.PlanSuccess{TerraformOutput: output},
		},
	}
}

func TestSummaryInput_LabelsPlansAndListsNotPlanned(t *testing.T) {
	input, ok := summaryInput([]command.ProjectResult{
		planResult("staging/web", changedPlan),
		planResult("production/web", unchangedPlan),
		{RepoRelDir: "production/db", ProjectCommandOutput: command.ProjectCommandOutput{Failure: "locked"}},
		{RepoRelDir: "eu/web", ProjectCommandOutput: command.ProjectCommandOutput{Error: errors.New("boom")}},
	}, PullContext{})
	Assert(t, ok, "expected input")
	Equals(t, "Status: 2 projects planned. Not planned (locked or failed): production/db, eu/web\n\n"+
		"## staging/web\n\n"+changedPlan+"\n\n"+
		"## production/web\n\n"+unchangedPlan, input)
}

func TestSummaryInput_NoneNotPlanned(t *testing.T) {
	input, ok := summaryInput([]command.ProjectResult{planResult("staging/web", changedPlan)}, PullContext{})
	Assert(t, ok, "expected input")
	Equals(t, "Status: 1 projects planned. Not planned (locked or failed): none\n\n## staging/web\n\n"+changedPlan, input)
}

func TestSummaryInput_SkipsWhenNoPlanHasChanges(t *testing.T) {
	_, ok := summaryInput([]command.ProjectResult{
		planResult("staging/web", unchangedPlan),
		{RepoRelDir: "production/db", ProjectCommandOutput: command.ProjectCommandOutput{Failure: "locked"}},
	}, PullContext{Diff: "diff"})
	Assert(t, !ok, "expected no input")
}

func TestSummarizePlans_SkipsWhenNoPlanHasChanges(t *testing.T) {
	t.Setenv(openRouterAPIKeyEnv, "unused")
	summary, cost := SummarizePlans([]command.ProjectResult{planResult("staging/web", unchangedPlan)}, PullContext{}, logging.NewNoopLogger(t))
	Equals(t, "", summary)
	Equals(t, 0.0, cost)
}

func TestSummaryInput_StartsWithPullRequest(t *testing.T) {
	input, ok := summaryInput([]command.ProjectResult{planResult("staging/web", changedPlan)},
		PullContext{Title: "Bump the AMI", Body: "Rolls staging.", Diff: "diff --git a/main.tf b/main.tf"})
	Assert(t, ok, "expected input")
	Equals(t, "# Pull request\n\nTitle: Bump the AMI\n\nDescription:\nRolls staging.\n\n"+
		"Diff:\ndiff --git a/main.tf b/main.tf\n\n# Plans\n\n"+
		"Status: 1 projects planned. Not planned (locked or failed): none\n\n## staging/web\n\n"+changedPlan, input)
}

func TestSummaryInput_CutsLongBody(t *testing.T) {
	input, _ := summaryInput([]command.ProjectResult{planResult("staging/web", changedPlan)},
		PullContext{Body: strings.Repeat("a", pullBodyMax+10), Diff: "diff"})
	Assert(t, strings.Contains(input, strings.Repeat("a", pullBodyMax)+"\n\nDiff:"), "expected the body cut at pullBodyMax")
}

func TestSummaryInput_LeavesOutPullRequestWithoutUsableDiff(t *testing.T) {
	for _, diff := range []string{"", strings.Repeat("a", pullDiffMax+1)} {
		input, ok := summaryInput([]command.ProjectResult{planResult("staging/web", changedPlan)},
			PullContext{Title: "Bump the AMI", Diff: diff})
		Assert(t, ok, "expected input")
		Assert(t, strings.HasPrefix(input, "Status: "), "expected no pull request section")
	}
}

func TestFormatSummary_LinksSummarizerAndGivesCost(t *testing.T) {
	Equals(t, "### Plan Summary\n\n- Update 2 ASGs (staging)\n\n<sub><i>Summary by [openrouter_summarizer.go]("+
		summarizerSourceURL+"). Run cost: $0.02.</i></sub>", formatSummary("- Update 2 ASGs (staging)", 0.0184))
}

func TestFormatSummary_SmallOrUnknownCost(t *testing.T) {
	link := "Summary by [openrouter_summarizer.go](" + summarizerSourceURL + ")."
	Equals(t, "### Plan Summary\n\ns\n\n<sub><i>"+link+" Run cost: under $0.01.</i></sub>", formatSummary("s", 0.004))
	Equals(t, "### Plan Summary\n\ns\n\n<sub><i>"+link+"</i></sub>", formatSummary("s", 0))
}
