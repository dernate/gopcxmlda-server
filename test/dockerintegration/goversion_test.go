package dockerintegration

import (
	"os"
	"strings"
	"testing"
)

// goVersionEnv names the Go release line that the server image is built with,
// as "1.27" or, as CI writes it, "1.27.x". Unset, the Dockerfile's own applies.
const goVersionEnv = "DOCKERINTEGRATION_GO_VERSION"

// serverBuildArgs are the build arguments of the server image.
func serverBuildArgs() map[string]*string {
	v := strings.TrimSuffix(os.Getenv(goVersionEnv), ".x")
	if v == "" {
		return nil
	}
	return map[string]*string{"GO_VERSION": &v}
}

func TestServerBuildArgs(t *testing.T) {
	for in, want := range map[string]string{"": "", "1.27": "1.27", "1.27.x": "1.27", "1.26.12": "1.26.12"} {
		t.Setenv(goVersionEnv, in)
		got := serverBuildArgs()
		if want == "" && got != nil || want != "" && (got["GO_VERSION"] == nil || *got["GO_VERSION"] != want) {
			t.Errorf("%q: %v", in, got)
		}
	}
}
