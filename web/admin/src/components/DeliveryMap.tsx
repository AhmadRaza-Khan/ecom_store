import { useEffect, useRef } from "react";
import L from "leaflet";
import "leaflet/dist/leaflet.css";
import type { Area } from "../lib/shipping";

export type MapMode = "pin" | "draw" | "view";

// DeliveryMap shows a location's pin and its delivery areas on OpenStreetMap
// tiles (specs 14 §2). In "pin" mode a click moves the pin (it can also be
// dragged); in "draw" mode clicks add points to the area being drawn.
export default function DeliveryMap({ pin, areas, active, mode, onPin, onPoint, className }: {
  pin: { lat: number; lng: number } | null;
  areas: Area[];
  active: number | null;
  mode: MapMode;
  onPin: (lat: number, lng: number) => void;
  onPoint: (lng: number, lat: number) => void;
  className?: string;
}) {
  const el = useRef<HTMLDivElement>(null);
  const map = useRef<L.Map | null>(null);
  const overlay = useRef<L.LayerGroup | null>(null);
  const handlers = useRef({ mode, onPin, onPoint });
  handlers.current = { mode, onPin, onPoint };

  useEffect(() => {
    if (!el.current) return;
    const m = L.map(el.current, { zoomControl: true, attributionControl: true }).setView(pin ? [pin.lat, pin.lng] : [25.2854, 51.531], pin ? 12 : 10);
    L.tileLayer("https://tile.openstreetmap.org/{z}/{x}/{y}.png", {
      maxZoom: 19, attribution: '&copy; <a href="https://www.openstreetmap.org/copyright">OpenStreetMap</a>',
    }).addTo(m);
    overlay.current = L.layerGroup().addTo(m);
    m.on("click", (e: L.LeafletMouseEvent) => {
      const h = handlers.current;
      if (h.mode === "pin") h.onPin(round(e.latlng.lat), round(e.latlng.lng));
      else if (h.mode === "draw") h.onPoint(round(e.latlng.lng), round(e.latlng.lat));
    });
    map.current = m;
    // The map is often mounted inside a card that is still laying out.
    const t = setTimeout(() => m.invalidateSize(), 50);
    return () => {
      clearTimeout(t);
      m.remove();
      map.current = null;
    };
    // The map is created once; later pins are applied below.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  useEffect(() => {
    const m = map.current, g = overlay.current;
    if (!m || !g) return;
    g.clearLayers();
    // Leaflet needs literal colours: read the design tokens.
    const css = getComputedStyle(document.documentElement);
    const brand = css.getPropertyValue("--brand").trim(), muted = css.getPropertyValue("--text-muted").trim();
    areas.forEach((a, i) => {
      const on = i === active;
      const style = { color: on ? brand : muted, weight: on ? 3 : 1.5, fillOpacity: on ? 0.15 : 0.06 };
      if (a.kind === "radius" && pin && Number(a.radius_km) > 0) {
        L.circle([pin.lat, pin.lng], { radius: Number(a.radius_km) * 1000, ...style }).bindTooltip(a.name).addTo(g);
      } else if (a.kind === "polygon" && a.polygon.length > 0) {
        const pts = a.polygon.map(([lng, lat]) => [lat, lng] as [number, number]);
        if (pts.length >= 3) L.polygon(pts, style).bindTooltip(a.name).addTo(g);
        else L.polyline(pts, style).addTo(g);
        if (on && mode === "draw") pts.forEach((p) => L.circleMarker(p, { radius: 4, color: brand, fillOpacity: 1 }).addTo(g));
      }
    });
    if (pin) {
      const icon = L.divIcon({ className: "", iconSize: [18, 18], iconAnchor: [9, 9],
        html: '<div style="width:18px;height:18px;border-radius:9999px;background:var(--brand);border:3px solid white;box-shadow:0 1px 4px rgb(0 0 0 / .4)"></div>' });
      const marker = L.marker([pin.lat, pin.lng], { icon, draggable: mode === "pin" }).addTo(g);
      marker.on("dragend", () => {
        const p = marker.getLatLng();
        handlers.current.onPin(round(p.lat), round(p.lng));
      });
    }
    m.getContainer().style.cursor = mode === "view" ? "" : "crosshair";
  }, [pin, areas, active, mode]);

  // Center on the pin when it is first known.
  const centered = useRef(!!pin);
  useEffect(() => {
    if (pin && !centered.current && map.current) {
      map.current.setView([pin.lat, pin.lng], 12);
      centered.current = true;
    }
  }, [pin]);

  return <div ref={el} dir="ltr" className={className ?? "h-80 w-full overflow-hidden rounded-lg ring-1 ring-stone-200"} />;
}

const round = (n: number) => Math.round(n * 1e6) / 1e6;
