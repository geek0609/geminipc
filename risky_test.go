package main

import "testing"

func TestEverydayDeletesAsk(t *testing.T) {
	for _, c := range []string{
		"rm -rfx a", "rm -xrf a", "rm -Prf a", "rm -rfW a", "rm -rfI a", "rm -Rf a", "rm -rfv a", "rm -frd a", "rm --one-file-system -rfv a",
		`gci C:\dir -Recurse:$true | rm`, "gci -r|rm", "gci -r|ri -Force", "ls -r|del", "gci C:\\dir -Recurse|Remove-Item", "Get-ChildItem -rec:$true|% { ri $_ }",
		"gci x -Recurse |\n  Where-Object { $_.Length -gt 5 } |\r\n  Remove-Item", "gci x -Recurse -File |\n  Remove-Item -Force", "gci x -Recurse | % {\n  rm $_\n}",
		"find . -name '*.log' | xargs rm", "find . | xargs -I {} rm {}", "find . | xargs -I{} rm {}", "find . | xargs -r0 rm", "find . | xargs -n1 -P 4 rm", "find . | xargs --max-args 1 rm", "find . | xargs --no-run-if-empty sudo rm", "find . | sudo -u a xargs rm", "find . -type f -print0 | xargs -0 rm -f", "find . | grep x | sudo xargs -n 5 /bin/rm -f",
		"shred -n 1 /dev/sda", "shred /dev/nvme0n1", "sudo shred -vz /dev/disk2",
	} {
		if !mustAsk(c) {
			t.Errorf("does not ask: %s", c)
		}
	}
	for _, c := range []string{
		"rm -Filter *.rar a", "rm -Force a", "Remove-Item -Filter r* a", "rm a -Confirm:$false", "ri a -Verbose", "rm a -ErrorAction Stop", "del a -Exclude r", "rm -Path rar.txt", "rm -Include *.r a", "rm -LiteralPath a", "rm -Credential x a", "rm -WhatIf a", "rm --force a", "rm --interactive=never a", "rm --verbose a", "rm --preserve-root a", "rm -fvx a", "rm my-rf a", "rm -- -rf.txt",
		"gci -Filter *.r|rm", "gci -ReadOnly|rm", "gci a|rm", "gci -r|sort", "gci -r|select Name", "gci -r|rmx", "gci -r > rm", "ls -r; rm a.txt",
		"gci x -Recurse |\n  sort\nrm a.txt", "gci x -Recurse\nrm a.txt", "gci x -Recurse | sort\nrm a.txt",
		"find . | xargs grep rm", "find . | xargs echo", "find a.txt; ls | xargs rm", "find . | xargs git rm", "find . | xargs -n 1 cat",
		"find . -print0 | xargs -0 grep rm", "find . | xargs -r grep rm", "find . | xargs -I{} echo rm {}", "find . | xargs -P 4 -n1 grep rm", "find . | time -p sort rm", "ls -r | grep rm", "dir -r | findstr rm",
		"git rm -r --cached a", "docker run --rm -it a ls -r", "npm run rm", "npm rm a", "cat /home/rm/a",
		"gci -Recurse:$false | rm", "del a.txt; gci -r|sls rm", "rm a.txt\ngci -r |\n  sls rm", "shred ~/dev/sda", "shred -u a.txt && ls /dev/sda",
		"shred a.txt", "shred -u dev/sda.txt", "shred -n 1 a.img",
	} {
		if mustAsk(c) {
			t.Errorf("asks: %s", c)
		}
	}
}
