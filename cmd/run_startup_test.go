package cmd

import (
	"embed"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRunService_RejectsDisabledCommitProtocolWithError(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("server:\n  enable-commit-protocol: false\n"), 0600))

	err := runService(&runFlags{config: cfgPath})
	require.Error(t, err)
	require.ErrorContains(t, err, "enable-commit-protocol")
}

func TestRunCommand_ExitsNonZeroWhenCommitProtocolDisabled(t *testing.T) {
	const helperEnv = "FNS_TEST_RUN_STARTUP_HELPER"
	if cfgPath := os.Getenv(helperEnv); cfgPath != "" {
		os.Args = []string{"fast-note-sync-service", "run", "-c", cfgPath}
		Execute(embed.FS{}, "")
		return
	}

	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("server:\n  enable-commit-protocol: false\n"), 0600))

	proc := exec.Command(os.Args[0], "-test.run=^TestRunCommand_ExitsNonZeroWhenCommitProtocolDisabled$")
	proc.Env = append(os.Environ(), helperEnv+"="+cfgPath)
	out, err := proc.CombinedOutput()

	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr, "expected non-zero exit when enable-commit-protocol is false; output:\n%s", string(out))
	require.NotEqual(t, 0, exitErr.ExitCode())
	require.Contains(t, string(out), "enable-commit-protocol")
}
