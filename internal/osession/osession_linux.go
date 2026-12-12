package osession

import (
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

func idOfPID(pid int) (string, bool) {
	c := bus()
	if c == nil {
		return "", false
	}
	var path dbus.ObjectPath
	if c.Object(login1, "/org/freedesktop/login1").Call("org.freedesktop.login1.Manager.GetSessionByPID", 0, uint32(pid)).Store(&path) != nil {
		return "", false
	}
	v, err := c.Object(login1, path).GetProperty("org.freedesktop.login1.Session.Id")
	if err != nil {
		return "", false
	}
	id, ok := v.Value().(string)
	return id, ok
}
