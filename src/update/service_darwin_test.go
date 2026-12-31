//go:build darwin

package update

import "testing"

func TestServiceManagedIgnoresUndeclaredLaunchdMarker(t *testing.T) {
	t.Setenv("XPC_SERVICE_NAME", "io.github.apimgr.scourli")
	if serviceManaged() {
		t.Fatal("undeclared XPC_SERVICE_NAME must not classify the process as managed")
	}
}
