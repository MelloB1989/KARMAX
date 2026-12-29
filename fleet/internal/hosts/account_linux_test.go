package hosts

import (
	"encoding/binary"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// With umask 002 a folder is its owner's private group's to write: that lets
// in nobody more, so root's fleetctl still finds the owner's fleetd.
func TestTheOwnersPrivateGroupMayWriteThere(t *testing.T) {
	quiet(t)
	emptyBook(t)
	dir := filepath.Join(t.TempDir(), "a b")
	yaml := filepath.Join(dir, "fleet.yaml")
	put(t, yaml, "")
	t.Setenv("FLEET_CONFIG", yaml)
	for p, mode := range map[string]os.FileMode{filepath.Dir(dir): 0o755, dir: 0o775, yaml: 0o664} {
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	gid := fi.Sys().(*syscall.Stat_t).Gid
	yours := fileOwner
	fileOwner = func(fi fs.FileInfo) (int, bool) {
		if fi.Name() == "fleet.yaml" || fi.Name() == "a b" {
			return stranger, true
		}
		return yours(fi)
	}
	oldP, oldG := passwdFile, groupFile
	t.Cleanup(func() { fileOwner, passwdFile, groupFile = yours, oldP, oldG })
	passwdFile, groupFile = filepath.Join(t.TempDir(), "passwd"), filepath.Join(t.TempDir(), "group")
	put(t, passwdFile, fmt.Sprintf("op:x:%d:%d::/home/op:/bin/sh\n", stranger, gid))
	heldBy(t, stranger)
	a := newBox(t, nil)
	ask := func() error {
		closeProven()
		return (&Conn{Base: a.URL, Fleetd: true, Token: tokA}).Do("GET", "/v1/x", nil, nil)
	}
	put(t, groupFile, fmt.Sprintf("op:x:%d:\n", gid))
	if err := ask(); err != nil || !a.saw(tokA) {
		t.Fatalf("%v, %q", err, a.tokens())
	}
	n := a.requests()
	refused := func(what string) {
		t.Helper()
		err := ask()
		if err == nil || a.requests() != n || !strings.Contains(err.Error(), "others can write "+yaml+" and "+dir+"; type: chmod g-w '"+yaml+"' '"+dir+"'") {
			t.Fatalf("%s: %v, %d requests", what, err, a.requests()-n)
		}
	}
	put(t, groupFile, fmt.Sprintf("op:x:%d:ada\n", gid))
	refused("another account in the group")
	// By a link in the path, each is still named once, as the person wrote it.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if _, why := yamlOwner(filepath.Join(link, "fleet.yaml")); !strings.Contains(why, "others can write "+filepath.Join(link, "fleet.yaml")+" and "+link+"; type:") {
		t.Fatalf("by a link: %q", why)
	}
	if err := os.Remove(groupFile); err != nil {
		t.Fatal(err)
	}
	refused("no list of groups")
	put(t, groupFile, fmt.Sprintf("op:x:%d:\n", gid))

	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := ask(); err == nil || a.requests() != n || !strings.Contains(err.Error(), "type: chmod go-w '"+dir+"'") {
		t.Fatalf("open to all: %v, %d requests", err, a.requests()-n)
	}
	if err := os.Chmod(dir, 0o775); err != nil {
		t.Fatal(err)
	}

	// An access list lets another account in, and shows as the group's bits.
	acl := binary.LittleEndian.AppendUint32(nil, 2)
	for _, e := range []struct {
		tag, perm uint16
		id        uint32
	}{{0x01, 7, ^uint32(0)}, {0x02, 7, stranger + 1}, {0x04, 7, ^uint32(0)}, {0x10, 7, ^uint32(0)}, {0x20, 5, ^uint32(0)}} {
		acl = binary.LittleEndian.AppendUint16(acl, e.tag)
		acl = binary.LittleEndian.AppendUint16(acl, e.perm)
		acl = binary.LittleEndian.AppendUint32(acl, e.id)
	}
	if err := syscall.Setxattr(dir, "system.posix_acl_access", acl, 0); err != nil {
		t.Skipf("no access lists here: %v", err)
	}
	if err := ask(); err == nil || a.requests() != n || !strings.Contains(err.Error(), "type: chmod g-w '"+dir+"'") {
		t.Fatalf("an access list: %v, %d requests", err, a.requests()-n)
	}
}

// A folder that the system shares is named, and no chmod is told for it.
func TestNoChmodIsToldForASharedFolder(t *testing.T) {
	dir := t.TempDir()
	yaml := filepath.Join(dir, "fleet.yaml")
	put(t, yaml, "")
	if err := os.Chmod(dir, 0o777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	yours := fileOwner
	t.Cleanup(func() { fileOwner = yours })
	fileOwner = func(fi fs.FileInfo) (int, bool) {
		if fi.Name() == "fleet.yaml" {
			return stranger, true
		}
		return 0, true
	}
	if uid, why := yamlOwner(yaml); uid != 0 || !strings.Contains(why, "others can write "+dir) || strings.Contains(why, "chmod") {
		t.Fatalf("%d, %q", uid, why)
	}
}
