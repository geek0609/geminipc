package main

import (
	"strings"
	"testing"
)

// Whoever finds a job in the list must be able to stop it.
func TestListedJobsCanBeStopped(t *testing.T) {
	forgetJobs(t)
	command := shellFor("Start-Sleep 60", "sleep 60")
	for range 5 {
		started := make(chan *job, 1)
		go func() { j, _ := startJob(command, t.TempDir()); started <- j }()
		var found *job
		for found == nil {
			found = openJob(command)
		}
		_, out, err := stopJobParts(found.id)
		j := <-started
		if err != nil || j != found || !strings.HasPrefix(out.state, "stopped") {
			t.Errorf("%q %v", out.state+out.text, err)
		}
		j.proc.kill()
		<-j.done
		j.remove()
	}
}

func TestJobThatCannotStart(t *testing.T) {
	forgetJobs(t)
	t.Setenv("PATH", t.TempDir()) // no shell
	log := logged(t)
	if j, err := startJob("echo x", t.TempDir()); err == nil || j != nil || openJob("echo x") != nil {
		t.Errorf("%v %v", j, err)
	}
	if !strings.Contains(log(), "RUN  echo x") {
		t.Errorf("what was tried is not shown: %s", log())
	}
}
