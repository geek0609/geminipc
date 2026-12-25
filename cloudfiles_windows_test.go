package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// cloudFolder makes the files and folders in a folder what they are in OneDrive, with the same function of
// Windows, and shows them as such. Windows hides that from most programs, but not always.
func cloudFolder(t *testing.T, root string) {
	t.Helper()
	cloud, nt := windows.NewLazySystemDLL("cldapi.dll"), windows.NewLazySystemDLL("ntdll.dll")
	show := nt.NewProc("RtlSetProcessPlaceholderCompatibilityMode")
	if cloud.Load() != nil || show.Find() != nil {
		t.Skip("this Windows has no cloud files")
	}
	text := windows.StringToUTF16Ptr
	id := []byte("geminipc test")
	type registration struct {
		size          uint32
		name, version *uint16
		root          *byte
		rootLength    uint32
		file          *byte
		fileLength    uint32
		provider      windows.GUID
	}
	type policies struct {
		size                               uint32
		hydration, population              [2]uint16
		inSync, hardLink, placeholderRight uint32
	}
	r := registration{name: text("geminipc test"), version: text("1"), root: &id[0], rootLength: uint32(len(id))}
	r.size = uint32(unsafe.Sizeof(r))
	p := policies{hydration: [2]uint16{2}, population: [2]uint16{3}}
	p.size = uint32(unsafe.Sizeof(p))
	if result, _, _ := cloud.NewProc("CfRegisterSyncRoot").Call(uintptr(unsafe.Pointer(text(root))), uintptr(unsafe.Pointer(&r)), uintptr(unsafe.Pointer(&p)), 0); result != 0 {
		t.Skipf("cloud files don't work here: %x", result)
	}
	before, _, _ := show.Call(2) // PHCM_EXPOSE_PLACEHOLDERS
	t.Cleanup(func() {
		show.Call(before & 0xff)
		entries, _ := os.ReadDir(root)
		for _, e := range entries {
			os.RemoveAll(filepath.Join(root, e.Name()))
		}
		cloud.NewProc("CfUnregisterSyncRoot").Call(uintptr(unsafe.Pointer(text(root))))
	})
	var paths []string
	filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if path != root {
			paths = append(paths, path)
		}
		return err
	})
	for i := len(paths) - 1; i >= 0; i-- {
		h, err := openObject(paths[i], windows.FILE_WRITE_DATA|windows.FILE_READ_ATTRIBUTES)
		if err != nil {
			t.Fatal(err)
		}
		result, _, _ := cloud.NewProc("CfConvertToPlaceholder").Call(uintptr(h), uintptr(unsafe.Pointer(&id[0])), uintptr(len(id)), 1, 0, 0)
		windows.CloseHandle(h)
		if info, err := os.Lstat(paths[i]); result != 0 || err != nil || info.Mode()&fs.ModeIrregular == 0 {
			t.Fatalf("%s is no cloud file: %x %v %v", paths[i], result, info, err)
		}
	}
}

func TestGrepInCloudFolder(t *testing.T) {
	tempHome(t)
	s := startServer(t)
	root := t.TempDir()
	put(t, filepath.Join(root, "sub", "a.txt"), "needle")
	put(t, filepath.Join(root, "node_modules", "b.txt"), "needle")
	put(t, filepath.Join(root, ".git", "c.txt"), "needle")
	cloudFolder(t, root)
	if got := callTool(t, s, "grep_files", object{"path": root, "query": "needle"}); got != "sub/a.txt:1: needle" {
		t.Errorf("got %q", got)
	}
	s.configureProtection(settings{Key: s.key, DenyPaths: []string{filepath.Join(root, "SUB")}})
	put(t, filepath.Join(root, "more", "b.txt"), "needle")
	for _, tool := range []string{"grep_files", "search_files"} {
		if got := callTool(t, s, tool, object{"path": root, "query": "needle"}); !strings.HasPrefix(got, "more/b.txt") || strings.Contains(got, "a.txt") {
			t.Errorf("%s: %s", tool, got)
		}
	}
}
