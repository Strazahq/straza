// Package windowsmsi tests deploy/windows/build-msi.sh without Docker.
package windowsmsi

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestBuildMSIFreeSpace holds the build to the free space of the output disk.
// A share of the disk says nothing on a large one, and df answers nothing for
// a folder that does not exist yet, which once skipped the check.
func TestBuildMSIFreeSpace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the script runs in a POSIX shell")
	}
	const head = "Filesystem 1024-blocks Used Available Capacity Mounted on\n"
	for _, tc := range []struct {
		name   string
		folder bool // the output folder is there before the run
		df     string
		builds bool
		says   string
	}{
		{"95 percent full with 110 GB free", true, head + "/dev/sda1 2306867200 2191523840 115343360 95% /", true, ""},
		{"half full with 2 GB free", false, head + "/dev/sda1 4194304 2097152 2097152 50% /", false, "has 2048 MB free and the build asks for 5120 MB"},
		{"just under the floor", true, head + "/dev/sda1 9000000 3757121 5242879 42% /", false, "has 5119 MB free"},
		{"at the floor", true, head + "/dev/sda1 9000000 3757120 5242880 42% /", true, ""},
		{"a disk name with a space", true, head + "C:/Program Files/Git 2306867200 2191523840 115343360 95% /", true, ""},
		{"a short disk whose name holds a space", false, head + "C:/Program Files/Git 2306867200 2305867200 1000000 100% /", false, "has 976 MB free"},
		{"a df without numbers", true, head + "none - - - - /", true, "cannot be read, so the build goes on without that check"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree, bin := t.TempDir(), t.TempDir()
			script, err := os.ReadFile("../../deploy/windows/build-msi.sh")
			if err != nil {
				t.Fatal(err)
			}
			for name, body := range map[string]string{
				"deploy/windows/build-msi.sh": string(script), "deploy/windows/straza.wxs": "", "deploy/windows/postprocess.sh": "",
				"deploy/windows/assert.sh": "", "deploy/windows/container-build.sh": "", "LICENSE": "", "LICENSE-APACHE": "", "NOTICE": "",
				"build/notices/THIRD_PARTY_NOTICES.txt": "", "straza.exe": "",
			} {
				write(t, filepath.Join(tree, name), body, 0o600)
			}
			// The stand-in for df answers like the real one: nothing for a missing folder.
			write(t, filepath.Join(bin, "df"), "#!/bin/sh\nfor d; do :; done\n[ -d \"$d\" ] || exit 1\ncat <<'END'\n"+tc.df+"\nEND\n", 0o700)
			ran := filepath.Join(tree, "docker-ran")
			write(t, filepath.Join(bin, "docker"), "#!/bin/sh\n: >'"+ran+"'\n", 0o700)

			out := filepath.Join(tree, "new", "dist")
			if tc.folder {
				if err := os.MkdirAll(out, 0o750); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("sh", filepath.Join(tree, "deploy/windows/build-msi.sh"), "windows", "amd64", // #nosec G204 -- the repo's own script
				filepath.Join(tree, "straza.exe"), "v1.2.3", out)
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "STRAZA_SNAPSHOT=")
			answer, err := cmd.CombinedOutput()
			_, statErr := os.Stat(ran)
			if built := err == nil && statErr == nil; built != tc.builds {
				t.Errorf("built = %v, want %v (%v):\n%s", built, tc.builds, err, answer)
			}
			if !strings.Contains(string(answer), tc.says) {
				t.Errorf("the answer does not say %q:\n%s", tc.says, answer)
			}
		})
	}
}

func write(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}
