//go:build windows

package worker

import (
	"os/exec"
	"time"
)

func configureProcessTree(cmd *exec.Cmd) {
	cmd.WaitDelay = 200 * time.Millisecond
}
