/*
Copyright 2026 The Operating System Manager contributors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package ospe

import (
	"os/exec"
	"testing"
)

// TestRunnerContract runs the shell self-check of the hook runner: run once, timeout, backoff,
// failure logging, restart on edit, and preKubelet running on every start.
func TestRunnerContract(t *testing.T) {
	for _, tool := range []string{"bash", "timeout", "sha256sum", "sed"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not available: %v", tool, err)
		}
	}

	out, err := exec.CommandContext(t.Context(), "bash", "ospe-run_test.sh", "ospe-run").CombinedOutput()
	if err != nil {
		t.Fatalf("runner self-check failed: %v\n%s", err, out)
	}
	t.Logf("%s", out)
}
