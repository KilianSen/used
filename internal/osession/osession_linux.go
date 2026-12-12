package osession

import (
	"os"
	"strconv"
	"syscall"

	"github.com/godbus/dbus/v5"
)

const login1 = "org.freedesktop.login1"

func bus() *dbus.Conn {
	c, err := dbus.SystemBus() // shared connection, never closed
	if err != nil {
		return nil
	}
	return c
}

func list() []Info {
	c := bus()
	if c == nil {
		return nil
	}
	var rows []struct {
		ID   string
		UID  uint32
		User string
		Seat string
		Path dbus.ObjectPath
	}
	if c.Object(login1, "/org/freedesktop/login1").Call("org.freedesktop.login1.Manager.ListSessions", 0).Store(&rows) != nil {
		return nil
	}
	var out []Info
	for _, r := range rows {
		var props map[string]dbus.Variant
		if c.Object(login1, r.Path).Call("org.freedesktop.DBus.Properties.GetAll", 0, "org.freedesktop.login1.Session").Store(&props) != nil {
			continue
		}
		class, _ := props["Class"].Value().(string)
		typ, _ := props["Type"].Value().(string)
		state, _ := props["State"].Value().(string)
		remote, _ := props["Remote"].Value().(bool)
		if class != "user" || state == "closing" || (typ != "x11" && typ != "wayland" && typ != "tty" && typ != "mir") {
			continue
		}
		out = append(out, Info{ID: r.ID, User: r.User, UID: int(r.UID), Remote: remote, Console: r.Seat == "seat0"})
	}
	return out
}

// displaySession: the graphical session of the user who owns pid.
func displaySession(c *dbus.Conn, pid int) (dbus.ObjectPath, bool) {
	fi, err := os.Stat("/proc/" + strconv.Itoa(pid))
	if err != nil {
		return "", false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return "", false
	}
	var user dbus.ObjectPath
	if c.Object(login1, "/org/freedesktop/login1").Call("org.freedesktop.login1.Manager.GetUser", 0, st.Uid).Store(&user) != nil {
		return "", false
	}
	v, err := c.Object(login1, user).GetProperty("org.freedesktop.login1.User.Display")
	if err != nil {
		return "", false
	}
	disp, ok := v.Value().([]any)
	if !ok || len(disp) != 2 {
		return "", false
	}
	path, _ := disp[1].(dbus.ObjectPath)
	return path, path != "" && path != "/"
}

func idOfPID(pid int) (string, bool) {
	c := bus()
	if c == nil {
		return "", false
	}
	var path dbus.ObjectPath
	if c.Object(login1, "/org/freedesktop/login1").Call("org.freedesktop.login1.Manager.GetSessionByPID", 0, uint32(pid)).Store(&path) != nil {
		// Not in a session scope: systemd user services and, on modern
		// desktops, apps and terminals run under user@UID.service. Use the
		// session that user is displaying (what logind itself does for a
		// caller asking about "its" session).
		var ok bool
		if path, ok = displaySession(c, pid); !ok {
			return "", false
		}
	}
	v, err := c.Object(login1, path).GetProperty("org.freedesktop.login1.Session.Id")
	if err != nil {
		return "", false
	}
	id, ok := v.Value().(string)
	return id, ok
}
