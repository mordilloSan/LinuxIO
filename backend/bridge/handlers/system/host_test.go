package system

import (
	"context"
	"errors"
	"testing"
)

func TestGetCurrentServerTimeHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := GetCurrentServerTime(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("GetCurrentServerTime error = %v, want context.Canceled", err)
	}
}

// A rename (hostname.set_hostname) runs in the job host, so a bridge that
// answered with its cached host information kept showing the old name.
func TestFetchHostInfoReadsTheHostnameAtEveryCall(t *testing.T) {
	name := "before"
	saved := osHostname
	osHostname = func() (string, error) { return name, nil }
	t.Cleanup(func() { osHostname = saved })

	for _, want := range []string{"before", "after"} {
		name = want
		info, err := FetchHostInfo(context.Background())
		if err != nil {
			t.Fatalf("FetchHostInfo: %v", err)
		}
		if info.Hostname != want {
			t.Fatalf("Hostname = %q, want %q", info.Hostname, want)
		}
	}
}
