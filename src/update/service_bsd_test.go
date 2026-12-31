//go:build freebsd || openbsd || netbsd

package update

import "testing"

func TestServiceManagedIgnoresUndeclaredRCPID(t *testing.T) {
	t.Setenv("RC_PID", "1234")
	if serviceManaged() {
		t.Fatal("undeclared RC_PID must not classify the process as managed")
	}
}
