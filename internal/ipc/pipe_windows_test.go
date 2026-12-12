package ipc

import (
	"context"
	"os"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Users get no FILE_APPEND_DATA (= FILE_CREATE_PIPE_INSTANCE on a pipe), so
// they can't open extra server instances of the daemon's pipe.
func TestPipeSDDLNoCreateInstanceForUsers(t *testing.T) {
	sd, err := windows.SecurityDescriptorFromString(pipeSDDL)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			t.Fatal(err)
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if sid.IsWellKnown(windows.WinAuthenticatedUserSid) &&
			ace.Mask&(windows.FILE_APPEND_DATA|windows.GENERIC_WRITE|windows.GENERIC_ALL|windows.WRITE_DAC|windows.WRITE_OWNER) != 0 {
			t.Fatalf("authenticated users get %#x", ace.Mask)
		}
	}
}

// Clients connect with the reduced access the DACL grants users, and see
// who serves.
func TestPipeDial(t *testing.T) {
	path := `\\.\pipe\used-test-` + time.Now().Format("150405.000000")
	ln, err := Listen(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := Dial(ctx, path)
	if err != nil {
		t.Fatalf("client can't connect: %v", err)
	}
	if srv := ServerOf(c); srv.PID != os.Getpid() || srv.System {
		t.Errorf("ServerOf: %+v, want our pid %d, not SYSTEM", srv, os.Getpid())
	}
	c.Close()
	if _, err := Listen(path, true); err == nil {
		t.Fatal("second Listen on a live pipe succeeded")
	}
	t.Setenv("USED_SYSTEM_SOCKET", "")
	if _, err := DialSystem(ctx, path); err == nil {
		t.Fatal("DialSystem accepted a pipe not served by SYSTEM")
	}
}
