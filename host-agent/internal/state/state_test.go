package state

import (
	"testing"

	agentv1 "github.com/sundayfun/forge/api/agent/v1alpha1"
	forgev1alpha1 "github.com/sundayfun/forge/api/v1alpha1"
)

func TestOperationJournalSurvivesRestart(t *testing.T) {
	directory := t.TempDir()
	want := &Operation{OperationReport: agentv1.OperationReport{ID: "operation-1", Type: forgev1alpha1.NodeOperationJoin, State: forgev1alpha1.NodeOperationRunning, Message: "running"}}
	if err := SaveOperation(directory, want); err != nil {
		t.Fatal(err)
	}
	got, err := LoadOperation(directory)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != want.ID || got.Type != want.Type || got.State != want.State {
		t.Fatalf("journal = %#v, want %#v", got, want)
	}
}
