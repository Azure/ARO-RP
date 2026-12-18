package main

// Copyright (c) Microsoft Corporation.
// Licensed under the Apache License 2.0.

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeDeployer records the order in which steps are called and can be told to
// fail on a given step.
type fakeDeployer struct {
	called               []string
	failOn               string
	predeployHealthcheck int
}

func (f *fakeDeployer) record(step string) error {
	f.called = append(f.called, step)
	if step == f.failOn {
		return errors.New("boom")
	}
	return nil
}

func (f *fakeDeployer) PreDeploy(_ context.Context, lbHealthcheckWaitTimeSec int) error {
	f.predeployHealthcheck = lbHealthcheckWaitTimeSec
	return f.record("predeploy")
}
func (f *fakeDeployer) DeployRP(context.Context) error       { return f.record("deployrp") }
func (f *fakeDeployer) UpgradeRP(context.Context) error      { return f.record("upgraderp") }
func (f *fakeDeployer) DeployGateway(context.Context) error  { return f.record("deploygateway") }
func (f *fakeDeployer) UpgradeGateway(context.Context) error { return f.record("upgradegateway") }
func (f *fakeDeployer) SaveVersion(context.Context) error    { return f.record("saveversion") }

var allSteps = []string{"predeploy", "deployrp", "upgraderp", "deploygateway", "upgradegateway", "saveversion"}

func TestDeployStepsOrder(t *testing.T) {
	// Guards the order that the original sequential code ran in.
	assert.Equal(t, allSteps, deploySteps)
	assert.Equal(t, "saveversion", deploySteps[len(deploySteps)-1], "saveversion must be last")
}

func TestSelectDeploySteps(t *testing.T) {
	type testCase struct {
		name    string
		arg     string
		want    []string
		wantErr string
	}

	tests := []testCase{
		{
			name: "empty name returns all six steps in order",
			arg:  "",
			want: allSteps,
		},
		{
			name: "mixed case is accepted",
			arg:  "DeployRP",
			want: []string{"deployrp"},
		},
		{
			name:    "unknown name returns an error",
			arg:     "deployeverything",
			wantErr: `invalid deploy step "deployeverything", must be one of: predeploy, deployrp, upgraderp, deploygateway, upgradegateway, saveversion`,
		},
		{
			name:    "a list is not accepted",
			arg:     "deployrp,upgraderp",
			wantErr: `invalid deploy step "deployrp,upgraderp", must be one of: predeploy, deployrp, upgraderp, deploygateway, upgradegateway, saveversion`,
		},
	}
	for _, step := range allSteps {
		tests = append(tests, testCase{
			name: "single step " + step,
			arg:  step,
			want: []string{step},
		})
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := selectDeploySteps(tt.arg)
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				assert.Nil(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestSelectDeployStepsDoesNotAliasDefault(t *testing.T) {
	got, err := selectDeploySteps("")
	require.NoError(t, err)
	got[0] = "mutated"
	assert.Equal(t, "predeploy", deploySteps[0])
}

func TestDeployStep(t *testing.T) {
	// Each step calls exactly its matching method, and on failure returns the
	// same error text as the original sequential code in deploy().
	wantErr := map[string]string{
		"predeploy":      "pre-deploy failed: boom",
		"deployrp":       "deploy RP failed: boom",
		"upgraderp":      "upgrade RP failed: boom",
		"deploygateway":  "deploy gateway failed: boom",
		"upgradegateway": "upgrade gateway failed: boom",
		"saveversion":    "save version failed: boom",
	}
	require.Len(t, wantErr, len(deploySteps))

	for _, step := range deploySteps {
		t.Run(step+" succeeds", func(t *testing.T) {
			f := &fakeDeployer{}
			require.NoError(t, deployStep(context.Background(), f, step))
			assert.Equal(t, []string{step}, f.called)
		})
		t.Run(step+" fails with original error text", func(t *testing.T) {
			f := &fakeDeployer{failOn: step}
			require.EqualError(t, deployStep(context.Background(), f, step), wantErr[step])
			assert.Equal(t, []string{step}, f.called)
		})
	}
}

func TestDeployStepUnknown(t *testing.T) {
	f := &fakeDeployer{}
	err := deployStep(context.Background(), f, "nope")
	require.EqualError(t, err, `unknown deploy step "nope"`)
	assert.Empty(t, f.called)
}

func TestDeployStepPreDeployHealthcheck(t *testing.T) {
	f := &fakeDeployer{}
	require.NoError(t, deployStep(context.Background(), f, "predeploy"))
	assert.Equal(t, 30, f.predeployHealthcheck, "lbHealthcheckWaitTimeSec must stay 30")
}

func TestRunDeploySteps(t *testing.T) {
	for _, tt := range []struct {
		name       string
		steps      []string
		failOn     string
		wantCalled []string
		wantErr    string
	}{
		{
			name:       "all steps run in order when no step given",
			steps:      deploySteps,
			wantCalled: allSteps,
		},
		{
			name:       "single step runs only that step",
			steps:      []string{"deploygateway"},
			wantCalled: []string{"deploygateway"},
		},
		{
			name:       "failure stops the sequence with the original error text",
			steps:      deploySteps,
			failOn:     "upgraderp",
			wantCalled: []string{"predeploy", "deployrp", "upgraderp"},
			wantErr:    "upgrade RP failed: boom",
		},
		{
			name:       "saveversion not reached when gateway upgrade fails",
			steps:      deploySteps,
			failOn:     "upgradegateway",
			wantCalled: []string{"predeploy", "deployrp", "upgraderp", "deploygateway", "upgradegateway"},
			wantErr:    "upgrade gateway failed: boom",
		},
		{
			name:       "single step failure has the same error text as in a full run",
			steps:      []string{"saveversion"},
			failOn:     "saveversion",
			wantCalled: []string{"saveversion"},
			wantErr:    "save version failed: boom",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeDeployer{failOn: tt.failOn}
			err := runDeploySteps(context.Background(), f, tt.steps)
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.wantCalled, f.called)
		})
	}
}
