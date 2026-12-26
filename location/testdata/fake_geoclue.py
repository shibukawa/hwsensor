#!/usr/bin/env python3
# A GeoClue 2 that is always at Tokyo station, for linux_test.go: the
# Manager, one Client and one Location, on the bus of DBUS_SYSTEM_BUS_ADDRESS.
# FAKE_GEOCLUE_DENY=1: Start is not allowed, as when the user says no.
# FAKE_GEOCLUE_NO_AGENT=1: GetClient is never answered, as GeoClue 2.7 does
# while the user has no agent.
import os, sys
import dbus, dbus.service, dbus.mainloop.glib
from gi.repository import GLib

dbus.mainloop.glib.DBusGMainLoop(set_as_default=True)
bus = dbus.bus.BusConnection(os.environ["DBUS_SYSTEM_BUS_ADDRESS"])
NAME = "org.freedesktop.GeoClue2"
PROPS = "org.freedesktop.DBus.Properties"
CLIENT_I = "org.freedesktop.GeoClue2.Client"
LOC_I = "org.freedesktop.GeoClue2.Location"
CLIENT = "/org/freedesktop/GeoClue2/Client/1"
LOC = "/org/freedesktop/GeoClue2/Location/1"
log = open(os.environ.get("FAKE_GEOCLUE_LOG", "/dev/null"), "a", buffering=1)


class Location(dbus.service.Object):
    @dbus.service.method(PROPS, in_signature="s", out_signature="a{sv}")
    def GetAll(self, iface):
        return {
            "Latitude": dbus.Double(35.681236), "Longitude": dbus.Double(139.767125),
            "Accuracy": dbus.Double(25.0), "Altitude": dbus.Double(-1.7976931348623157e308),
            "Speed": dbus.Double(-1.0), "Heading": dbus.Double(90.0),
            "Description": "", "Timestamp": dbus.Struct((dbus.UInt64(1766631845), dbus.UInt64(500000)), signature="tt"),
        }


class Client(dbus.service.Object):
    props = {"DesktopId": "", "RequestedAccuracyLevel": dbus.UInt32(0), "Location": dbus.ObjectPath("/")}

    @dbus.service.method(PROPS, in_signature="ssv")
    def Set(self, iface, name, value):
        log.write(f"set {name}={value}\n")
        self.props[name] = value

    @dbus.service.method(PROPS, in_signature="ss", out_signature="v")
    def Get(self, iface, name):
        return self.props[name]

    @dbus.service.method(CLIENT_I)
    def Start(self):
        log.write("start\n")
        if os.environ.get("FAKE_GEOCLUE_DENY"):
            raise dbus.exceptions.DBusException("not allowed", name="org.freedesktop.DBus.Error.AccessDenied")
        GLib.timeout_add(100, self.update)

    @dbus.service.method(CLIENT_I)
    def Stop(self):
        log.write("stop\n")

    def update(self):
        self.props["Location"] = dbus.ObjectPath(LOC)
        self.LocationUpdated(dbus.ObjectPath("/"), dbus.ObjectPath(LOC))
        return False

    @dbus.service.signal(CLIENT_I, signature="oo")
    def LocationUpdated(self, old, new):
        pass


class Manager(dbus.service.Object):
    @dbus.service.method("org.freedesktop.GeoClue2.Manager", out_signature="o",
                         async_callbacks=("reply", "error"))
    def GetClient(self, reply, error):
        log.write("get client\n")
        if not os.environ.get("FAKE_GEOCLUE_NO_AGENT"):
            reply(dbus.ObjectPath(CLIENT))


name = dbus.service.BusName(NAME, bus)
Manager(bus, "/org/freedesktop/GeoClue2/Manager")
Client(bus, CLIENT)
Location(bus, LOC)
print("ready", flush=True)
GLib.MainLoop().run()
