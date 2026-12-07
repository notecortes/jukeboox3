#!/usr/bin/env python3
"""
AuraBox MPRIS2 Bridge para escritorios Linux (GNOME / KDE / XFCE).
Registra org.mpris.MediaPlayer2.aurabox en la sesión D-Bus del usuario para que
las teclas multimedia de teclados Logitech (KEY_PLAYPAUSE, Next, Prev, Stop)
controlen AuraBox incluso sin tener la pestaña del navegador enfocada.
"""

import json
import os
import threading
import time
import urllib.error
import urllib.request

from gi.repository import Gio, GLib

AURABOX_URL = os.environ.get("AURABOX_URL", "http://127.0.0.1:4080").rstrip("/")
BUS_NAME = "org.mpris.MediaPlayer2.aurabox"
OBJECT_PATH = "/org/mpris/MediaPlayer2"

MPRIS_INTROSPECTION_XML = """
<node>
  <interface name="org.mpris.MediaPlayer2">
    <method name="Raise"/>
    <method name="Quit"/>
    <property name="CanQuit" type="b" access="read"/>
    <property name="CanRaise" type="b" access="read"/>
    <property name="HasTrackList" type="b" access="read"/>
    <property name="Identity" type="s" access="read"/>
    <property name="DesktopEntry" type="s" access="read"/>
    <property name="SupportedUriSchemes" type="as" access="read"/>
    <property name="SupportedMimeTypes" type="as" access="read"/>
  </interface>
  <interface name="org.mpris.MediaPlayer2.Player">
    <method name="Next"/>
    <method name="Previous"/>
    <method name="Pause"/>
    <method name="PlayPause"/>
    <method name="Stop"/>
    <method name="Play"/>
    <method name="Seek">
      <arg direction="in" name="Offset" type="x"/>
    </method>
    <method name="SetPosition">
      <arg direction="in" name="TrackId" type="o"/>
      <arg direction="in" name="Position" type="x"/>
    </method>
    <method name="OpenUri">
      <arg direction="in" name="Uri" type="s"/>
    </method>
    <signal name="Seeked">
      <arg name="Position" type="x"/>
    </signal>
    <property name="PlaybackStatus" type="s" access="read"/>
    <property name="Rate" type="d" access="readwrite"/>
    <property name="Metadata" type="a{sv}" access="read"/>
    <property name="Volume" type="d" access="readwrite"/>
    <property name="Position" type="x" access="read"/>
    <property name="MinimumRate" type="d" access="read"/>
    <property name="MaximumRate" type="d" access="read"/>
    <property name="CanGoNext" type="b" access="read"/>
    <property name="CanGoPrevious" type="b" access="read"/>
    <property name="CanPlay" type="b" access="read"/>
    <property name="CanPause" type="b" access="read"/>
    <property name="CanSeek" type="b" access="read"/>
    <property name="CanControl" type="b" access="read"/>
  </interface>
</node>
"""


# build_local_opener crea un cliente HTTP sin proxy para comunicar con AuraBox en localhost.
def build_local_opener():
    return urllib.request.build_opener(urllib.request.ProxyHandler({}))


class AuraBoxMPRISService:
    """Servicio D-Bus MPRIS2 que sincroniza estado y teclas multimedia con AuraBox."""

    # __init__ inicializa el estado local, el cliente HTTP y el bucle de eventos GLib.
    def __init__(self, loop):
        self.loop = loop
        self.opener = build_local_opener()
        self.conn = None
        self.lock = threading.Lock()
        self.state = {
            "status": "stop",
            "volume": 65,
            "elapsed_time": 0,
            "duration": 0,
            "current_track": None,
            "stream_title": "",
        }
        self.node_info = Gio.DBusNodeInfo.new_for_xml(MPRIS_INTROSPECTION_XML)

    # api_call envía comandos HTTP GET/POST a la API REST local de AuraBox.
    def api_call(self, path, method="GET", timeout=3):
        url = f"{AURABOX_URL}{path}"
        data = b"" if method == "POST" else None
        req = urllib.request.Request(url, data=data, method=method)
        try:
            with self.opener.open(req, timeout=timeout) as resp:
                raw = resp.read().decode("utf-8", errors="replace")
                return json.loads(raw) if raw else {}
        except Exception:
            return None

    # mpris_playback_status traduce el estado de MPD ('play', 'pause', 'stop') al estándar MPRIS2.
    def mpris_playback_status(self):
        with self.lock:
            st = (self.state.get("status") or "stop").lower()
        if st == "play":
            return "Playing"
        if st == "pause":
            return "Paused"
        return "Stopped"

    # build_metadata_variant construye el diccionario a{sv} MPRIS2 con título, artista, álbum y carátula.
    def build_metadata_variant(self):
        with self.lock:
            track = self.state.get("current_track") or {}
            stream_title = (self.state.get("stream_title") or "").strip()
            dur = float(self.state.get("duration") or track.get("duration") or 0)

        tid = int(track.get("id") or 0)
        safe_id = tid if tid > 0 else 1
        meta = {
            "mpris:trackid": GLib.Variant("o", f"/org/aurabox/track/{safe_id}"),
        }
        title = stream_title or track.get("title") or "AuraBox Hi-Fi"
        artist = track.get("artist") or "AuraBox"
        album = track.get("album") or ""
        cover_url = track.get("cover_url") or ""
        if cover_url.startswith("/"):
            cover_url = f"{AURABOX_URL}{cover_url}"

        meta["xesam:title"] = GLib.Variant("s", str(title))
        meta["xesam:artist"] = GLib.Variant("as", [str(artist)])
        if album:
            meta["xesam:album"] = GLib.Variant("s", str(album))
        if dur > 0:
            meta["mpris:length"] = GLib.Variant("x", int(dur * 1_000_000))
        if cover_url:
            meta["mpris:artUrl"] = GLib.Variant("s", str(cover_url))
        return GLib.Variant("a{sv}", meta)

    # emit_properties_changed notifica a GNOME los cambios de reproducción o canción en curso.
    def emit_properties_changed(self):
        if not self.conn:
            return False
        changed = GLib.Variant(
            "a{sv}",
            {
                "PlaybackStatus": GLib.Variant("s", self.mpris_playback_status()),
                "Metadata": self.build_metadata_variant(),
            },
        )
        invalidated = GLib.Variant("as", [])
        try:
            self.conn.emit_signal(
                None,
                OBJECT_PATH,
                "org.freedesktop.DBus.Properties",
                "PropertiesChanged",
                GLib.Variant.new_tuple(
                    GLib.Variant("s", "org.mpris.MediaPlayer2.Player"),
                    changed,
                    invalidated,
                ),
            )
        except Exception:
            pass
        return False

    # apply_player_state actualiza el snapshot interno y programa la notificación D-Bus si cambió algo relevante.
    def apply_player_state(self, data):
        if not isinstance(data, dict):
            return
        with self.lock:
            old_status = self.state.get("status")
            old_track = (self.state.get("current_track") or {}).get("id")
            old_stream = self.state.get("stream_title")
            self.state.update(data)
            new_status = self.state.get("status")
            new_track = (self.state.get("current_track") or {}).get("id")
            new_stream = self.state.get("stream_title")

        if old_status != new_status or old_track != new_track or old_stream != new_stream:
            GLib.idle_add(self.emit_properties_changed)

    # sse_listener mantiene una conexión en tiempo real con /api/events para reflejar cambios instantáneos.
    def sse_listener(self):
        while True:
            initial = self.api_call("/api/status")
            if initial:
                self.apply_player_state(initial)
            try:
                req = urllib.request.Request(f"{AURABOX_URL}/api/events", method="GET")
                with self.opener.open(req, timeout=60) as resp:
                    event_name = ""
                    for raw_line in resp:
                        line = raw_line.decode("utf-8", errors="replace").rstrip("\r\n")
                        if line.startswith("event:"):
                            event_name = line[6:].strip()
                        elif line.startswith("data:") and event_name == "player_state":
                            try:
                                payload = json.loads(line[5:].strip())
                                self.apply_player_state(payload)
                            except Exception:
                                pass
            except Exception:
                time.sleep(2.0)

    # handle_method_call atiende las llamadas D-Bus enviadas por GNOME cuando pulsas teclas multimedia.
    def handle_method_call(self, connection, sender, object_path, interface_name, method_name, parameters, invocation):
        if interface_name == "org.mpris.MediaPlayer2.Player":
            if method_name == "PlayPause":
                threading.Thread(target=self.api_call, args=("/api/player/toggle", "POST"), daemon=True).start()
            elif method_name == "Play":
                threading.Thread(target=self.api_call, args=("/api/player/play", "POST"), daemon=True).start()
            elif method_name in ("Pause", "Stop"):
                threading.Thread(target=self.api_call, args=("/api/player/pause", "POST"), daemon=True).start()
            elif method_name == "Next":
                threading.Thread(target=self.api_call, args=("/api/player/next", "POST"), daemon=True).start()
            elif method_name == "Previous":
                threading.Thread(target=self.api_call, args=("/api/player/prev", "POST"), daemon=True).start()
            elif method_name == "Seek":
                offset_us = parameters.unpack()[0]
                with self.lock:
                    cur_sec = float(self.state.get("elapsed_time") or 0)
                target = max(0, cur_sec + (offset_us / 1_000_000.0))
                threading.Thread(
                    target=self.api_call,
                    args=(f"/api/player/seek?seconds={target:.2f}", "POST"),
                    daemon=True,
                ).start()
            elif method_name == "SetPosition":
                _, pos_us = parameters.unpack()
                target = max(0, pos_us / 1_000_000.0)
                threading.Thread(
                    target=self.api_call,
                    args=(f"/api/player/seek?seconds={target:.2f}", "POST"),
                    daemon=True,
                ).start()
        invocation.return_value(None)

    # handle_get_property devuelve las propiedades MPRIS2 consultadas por el escritorio Ubuntu/GNOME.
    def handle_get_property(self, connection, sender, object_path, interface_name, property_name):
        if interface_name == "org.mpris.MediaPlayer2":
            props = {
                "CanQuit": GLib.Variant("b", False),
                "CanRaise": GLib.Variant("b", False),
                "HasTrackList": GLib.Variant("b", False),
                "Identity": GLib.Variant("s", "AuraBox Hi-Fi"),
                "DesktopEntry": GLib.Variant("s", "aurabox"),
                "SupportedUriSchemes": GLib.Variant("as", []),
                "SupportedMimeTypes": GLib.Variant("as", []),
            }
            return props.get(property_name)

        if interface_name == "org.mpris.MediaPlayer2.Player":
            with self.lock:
                vol = float(self.state.get("volume") or 65) / 100.0
                pos_us = int(float(self.state.get("elapsed_time") or 0) * 1_000_000)
            if property_name == "PlaybackStatus":
                return GLib.Variant("s", self.mpris_playback_status())
            if property_name == "Metadata":
                return self.build_metadata_variant()
            if property_name == "Volume":
                return GLib.Variant("d", max(0.0, min(1.0, vol)))
            if property_name == "Position":
                return GLib.Variant("x", max(0, pos_us))
            if property_name in ("Rate", "MinimumRate", "MaximumRate"):
                return GLib.Variant("d", 1.0)
            if property_name in ("CanGoNext", "CanGoPrevious", "CanPlay", "CanPause", "CanSeek", "CanControl"):
                return GLib.Variant("b", True)
        return None

    # handle_set_property permite ajustar el volumen de AuraBox desde controles MPRIS del sistema.
    def handle_set_property(self, connection, sender, object_path, interface_name, property_name, value):
        if interface_name == "org.mpris.MediaPlayer2.Player" and property_name == "Volume":
            vol_pct = max(0, min(100, int(round(float(value.unpack()) * 100))))
            threading.Thread(
                target=self.api_call,
                args=(f"/api/player/volume?value={vol_pct}", "POST"),
                daemon=True,
            ).start()
            return True
        return False

    # on_bus_acquired registra ambas interfaces MPRIS2 al obtener la sesión D-Bus.
    def on_bus_acquired(self, connection, name):
        self.conn = connection
        for iface in self.node_info.interfaces:
            connection.register_object(
                OBJECT_PATH,
                iface,
                self.handle_method_call,
                self.handle_get_property,
                self.handle_set_property,
            )

    # start arranca el hilo SSE y adquiere el nombre org.mpris.MediaPlayer2.aurabox en D-Bus.
    def start(self):
        threading.Thread(target=self.sse_listener, daemon=True).start()
        Gio.bus_own_name(
            Gio.BusType.SESSION,
            BUS_NAME,
            Gio.BusNameOwnerFlags.NONE,
            self.on_bus_acquired,
            None,
            None,
        )


# main inicia el servicio MPRIS2 de AuraBox hasta recibir señal de parada.
def main():
    loop = GLib.MainLoop()
    service = AuraBoxMPRISService(loop)
    service.start()
    try:
        loop.run()
    except KeyboardInterrupt:
        loop.quit()


if __name__ == "__main__":
    main()
