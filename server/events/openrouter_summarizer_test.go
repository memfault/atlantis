// Copyright 2025 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"errors"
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
	})
	Assert(t, ok, "expected input")
	Equals(t, "Status: 2 projects planned. Not planned (locked or failed): production/db, eu/web\n\n"+
		"## staging/web\n\n"+changedPlan+"\n\n"+
		"## production/web\n\n"+unchangedPlan, input)
}

func TestSummaryInput_NoneNotPlanned(t *testing.T) {
	input, ok := summaryInput([]command.ProjectResult{planResult("staging/web", changedPlan)})
	Assert(t, ok, "expected input")
	Equals(t, "Status: 1 projects planned. Not planned (locked or failed): none\n\n## staging/web\n\n"+changedPlan, input)
}

func TestSummaryInput_SkipsWhenNoPlanHasChanges(t *testing.T) {
	_, ok := summaryInput([]command.ProjectResult{
		planResult("staging/web", unchangedPlan),
		{RepoRelDir: "production/db", ProjectCommandOutput: command.ProjectCommandOutput{Failure: "locked"}},
	})
	Assert(t, !ok, "expected no input")
}

func TestSummarizePlans_SkipsWhenNoPlanHasChanges(t *testing.T) {
	t.Setenv(openRouterAPIKeyEnv, "unused")
	summary := SummarizePlans([]command.ProjectResult{planResult("staging/web", unchangedPlan)}, logging.NewNoopLogger(t))
	Equals(t, "", summary)
}
