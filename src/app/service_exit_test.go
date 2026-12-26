package app

import (
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/apimgr/scourli/src/svcmgr"
)

func TestServiceOperationExitCode(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want int
	}{
		{name: "ordinary failure", err: errors.New("service operation failed"), want: 1},
		{name: "wrapped unavailable manager", err: fmt.Errorf("install service: %w", svcmgr.ErrNoServiceManager), want: 69},
		{name: "wrapped permission failure", err: fmt.Errorf("start service: %w", os.ErrPermission), want: 77},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := serviceOperationExitCode(test.err); got != test.want {
				t.Fatalf("serviceOperationExitCode(%v) = %d, want %d", test.err, got, test.want)
			}
		})
	}
}
