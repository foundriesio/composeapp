package compose

import (
	"reflect"
	"testing"

	"github.com/docker/docker/api/types/container"
)

func TestRunningApps(t *testing.T) {
	ctr := func(app string, state string) container.Summary {
		return container.Summary{State: state, Labels: map[string]string{workingDirLabel: "/compose-apps/" + app}}
	}
	apps := runningApps([]container.Summary{
		ctr("running", "running"), ctr("running", "exited"),
		ctr("restarting", "restarting"),
		ctr("paused", "paused"),
		ctr("stopped", "exited"), ctr("stopped", "created"), ctr("stopped", "dead"),
	})
	expected := map[string]bool{"running": true, "restarting": true, "paused": true}
	if !reflect.DeepEqual(apps, expected) {
		t.Errorf("expected %v, got %v", expected, apps)
	}
}
