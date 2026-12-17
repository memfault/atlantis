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

type fakePullDiffGetter struct {
	diff string
	err  error
}

func (f fakePullDiffGetter) GetPullRequestDiff(logging.SimpleLogging, models.Repo, int) (string, error) {
	return f.diff, f.err
}

func summaryCtx(t *testing.T) *command.Context {
	return &command.Context{
		Log:  logging.NewNoopLogger(t),
		Pull: models.PullRequest{Num: 1, Title: "Bump the AMI", Body: "Rolls staging."},
	}
}

func TestPullContext_HasTitleBodyAndDiff(t *testing.T) {
	c := &PullUpdater{PullDiffGetter: fakePullDiffGetter{diff: "diff"}}
	Equals(t, PullContext{Title: "Bump the AMI", Body: "Rolls staging.", Diff: "diff"}, c.pullContext(summaryCtx(t)))
}

func TestPullContext_NoDiffWithoutGetter(t *testing.T) {
	Equals(t, PullContext{Title: "Bump the AMI", Body: "Rolls staging."}, (&PullUpdater{}).pullContext(summaryCtx(t)))
}

func TestPullContext_NoDiffWhenGetterFails(t *testing.T) {
	c := &PullUpdater{PullDiffGetter: fakePullDiffGetter{err: errors.New("too large")}}
	Equals(t, PullContext{Title: "Bump the AMI", Body: "Rolls staging."}, c.pullContext(summaryCtx(t)))
}
