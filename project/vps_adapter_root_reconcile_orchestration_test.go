package project

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestRunDeployReconcilesRootBeforeBuildAndStopsWhenDeclined(t *testing.T) {
	for _, test := range []struct {
		name       string
		proceed    bool
		wantEvents string
	}{
		{name: "accepted", proceed: true, wantEvents: "reconcile,build,upload,activate"},
		{name: "declined", proceed: false, wantEvents: "reconcile"},
	} {
		t.Run(test.name, func(t *testing.T) {
			project := testProjectContext(t, deploymentTestManifest())
			base := &runDeployPhasesTestClient{
				fakeAdapterClient: &fakeAdapterClient{readinessQueue: [][]Check{{
					{ID: "DATABASE_URL", Status: CheckReady, Required: true},
					{ID: "REDIS_ADMIN", Status: CheckReady, Required: true},
				}}},
			}
			client := &deployRootReconciliationTestClient{runDeployPhasesTestClient: base, proceed: test.proceed}
			ui := &fakeSetupUI{confirms: []bool{true}}

			if err := RunDeploy(context.Background(), project, client, ui); err != nil {
				t.Fatalf("RunDeploy() error = %v", err)
			}
			if got := strings.Join(client.events, ","); got != test.wantEvents {
				t.Fatalf("deploy events = %q, want %q", got, test.wantEvents)
			}
		})
	}
}

type deployRootReconciliationTestClient struct {
	*runDeployPhasesTestClient
	proceed      bool
	reconcileErr error
}

func (client *deployRootReconciliationTestClient) reconcileManifestRoot(ProjectContext, SetupUI) (bool, error) {
	client.events = append(client.events, "reconcile")
	return client.proceed, client.reconcileErr
}

func TestRunUploadReconcilesRootBeforeResolvingTargetAndUpload(t *testing.T) {
	const releaseID = "1111111111111111111111111111111111111111"
	for _, test := range []struct {
		name       string
		proceed    bool
		wantEvents string
	}{
		{name: "accepted", proceed: true, wantEvents: "reconcile,snapshot,upload"},
		{name: "declined", proceed: false, wantEvents: "reconcile"},
	} {
		t.Run(test.name, func(t *testing.T) {
			project := testProjectContext(t, deploymentTestManifest())
			base := &combinedDeployTestClient{target: releaseTargetSnapshot{display: "production"}}
			client := &uploadRootReconciliationTestClient{combinedDeployTestClient: base, proceed: test.proceed}
			ui := &fakeSetupUI{confirms: []bool{true}}

			err := RunUpload(context.Background(), project, client, releaseID, ui)
			if err != nil {
				t.Fatalf("RunUpload() error = %v", err)
			}
			if got := strings.Join(client.events, ","); got != test.wantEvents {
				t.Fatalf("upload events = %q, want %q", got, test.wantEvents)
			}
		})
	}
}

type uploadRootReconciliationTestClient struct {
	*combinedDeployTestClient
	proceed      bool
	reconcileErr error
}

func (client *uploadRootReconciliationTestClient) reconcileManifestRoot(ProjectContext, SetupUI) (bool, error) {
	client.events = append(client.events, "reconcile")
	return client.proceed, client.reconcileErr
}

func (client *uploadRootReconciliationTestClient) resolveReleaseTarget(ProjectContext) (releaseTargetSnapshot, error) {
	client.events = append(client.events, "snapshot")
	return client.target, nil
}

func (client *uploadRootReconciliationTestClient) uploadReleaseToTarget(context.Context, ProjectContext, string, releaseTargetSnapshot) error {
	client.events = append(client.events, "upload")
	return nil
}

func TestRunDeployReturnsReconciliationErrorsBeforeBuild(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	failure := errors.New("target profile changed")
	base := &runDeployPhasesTestClient{
		fakeAdapterClient: &fakeAdapterClient{readinessQueue: [][]Check{{
			{ID: "DATABASE_URL", Status: CheckReady, Required: true},
			{ID: "REDIS_ADMIN", Status: CheckReady, Required: true},
		}}},
	}
	client := &deployRootReconciliationTestClient{runDeployPhasesTestClient: base, proceed: false, reconcileErr: failure}
	ui := &fakeSetupUI{confirms: []bool{true}}

	err := RunDeploy(context.Background(), project, client, ui)
	if !errors.Is(err, failure) || !strings.Contains(err.Error(), "reconcile deployment target root") {
		t.Fatalf("RunDeploy() error = %v, want wrapped reconciliation failure", err)
	}
	if got := strings.Join(client.events, ","); got != "reconcile" {
		t.Fatalf("deploy events = %q, want reconciliation only", got)
	}
}

func TestRunUploadReturnsReconciliationErrorsBeforeTargetResolution(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	failure := errors.New("interactive confirmation is required")
	client := &uploadRootReconciliationTestClient{
		combinedDeployTestClient: &combinedDeployTestClient{target: releaseTargetSnapshot{display: "production"}},
		reconcileErr:             failure,
	}
	ui := &fakeSetupUI{confirms: []bool{true}}

	err := RunUpload(context.Background(), project, client, "1111111111111111111111111111111111111111", ui)
	if !errors.Is(err, failure) || !strings.Contains(err.Error(), "reconcile upload target root") {
		t.Fatalf("RunUpload() error = %v, want wrapped reconciliation failure", err)
	}
	if got := strings.Join(client.events, ","); got != "reconcile" {
		t.Fatalf("upload events = %q, want reconciliation only", got)
	}
}
