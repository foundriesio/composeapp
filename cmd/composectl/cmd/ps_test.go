package composectl

import (
	"testing"

	"github.com/docker/docker/api/types/container"
)

func TestServicesState(t *testing.T) {
	srvWithPolicy := func(status string, exitCode int, policy container.RestartPolicyMode) *Service {
		state := &container.State{Status: status, ExitCode: exitCode}
		return &Service{State: status, completed: isCompleted(state, container.RestartPolicy{Name: policy})}
	}
	srv := func(status string, exitCode int) *Service {
		return srvWithPolicy(status, exitCode, container.RestartPolicyDisabled)
	}
	running := srv("running", 0)
	completed := srv("exited", 0)
	failed := srv("exited", 1)
	unknown := &Service{State: "unknown"}

	for name, tc := range map[string]struct {
		services []*Service
		expected string
	}{
		"running":               {[]*Service{running}, "running"},
		"running and completed": {[]*Service{running, completed}, "running"},
		"completed and running": {[]*Service{completed, running}, "running"},
		"running and failed":    {[]*Service{running, failed}, "not running"},
		"running and completed, on-failure": {
			[]*Service{running, srvWithPolicy("exited", 0, container.RestartPolicyOnFailure)}, "running"},
		"running and stopped, always": {
			[]*Service{running, srvWithPolicy("exited", 0, container.RestartPolicyAlways)}, "not running"},
		"running and stopped, unless-stopped": {
			[]*Service{running, srvWithPolicy("exited", 0, container.RestartPolicyUnlessStopped)}, "not running"},
		"running and created":              {[]*Service{running, srv("created", 0)}, "not running"},
		"running and paused":               {[]*Service{running, srv("paused", 0)}, "not running"},
		"running and restarting":           {[]*Service{running, srv("restarting", 0)}, "not running"},
		"running and missing":              {[]*Service{running, {State: "missing"}}, "not running"},
		"running and unknown exit code":    {[]*Service{running, {State: "exited"}}, "not running"},
		"running and failed, once healthy": {[]*Service{running, {State: "exited", Health: "healthy"}}, "not running"},
		"running and unknown":              {[]*Service{running, unknown}, "unknown"},
		"unknown, running and failed":      {[]*Service{unknown, running, failed}, "not running"},
		"failed, unknown and completed":    {[]*Service{failed, unknown, completed}, "not running"},
		"unknown and completed":            {[]*Service{unknown, completed}, "not running"},
		"all completed":                    {[]*Service{completed, completed}, "not running"},
		"no services":                      {nil, "not running"},
	} {
		t.Run(name, func(t *testing.T) {
			if state := servicesState(tc.services); state != tc.expected {
				t.Errorf("expected %q, got %q", tc.expected, state)
			}
		})
	}
}
