//go:build linux

package update

import "testing"

func TestServiceManagedUsesOnlyInvocationID(t *testing.T) {
	t.Setenv("INVOCATION_ID", "")
	t.Setenv("JOURNAL_STREAM", "9:12345")
	if serviceManaged() {
		t.Fatal("JOURNAL_STREAM alone must not classify the process as systemd-managed")
	}

	t.Setenv("INVOCATION_ID", "unit-instance")
	if !serviceManaged() {
		t.Fatal("INVOCATION_ID must classify the process as systemd-managed")
	}
}
