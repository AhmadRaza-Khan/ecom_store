export type CountrySel = { code: string; provinces: string[] };

export type RateType = "flat" | "price_based" | "weight_based" | "carrier";

export type Rate = {
  id?: string; name: string; type: RateType; price: string; min: string | null; max: string | null; free_over: string | null;
  transit: "" | "economy" | "standard" | "express"; description: string;
  // Courier-calculated rates.
  carrier?: string; carrier_service?: string; markup_percent?: string; markup_fixed?: string; fallback?: string | null;
};

export type Zone = { id?: string; name: string; countries: CountrySel[]; rates: Rate[] };

export type LocationRef = { id: string; name: string; is_active: boolean };

export type Group = { id?: string; location_ids: string[]; locations?: LocationRef[]; zones: Zone[] };

export type Profile = {
  id: string; name: string; is_default: boolean; products_count: number; variants_count: number; groups: Group[];
  currency: string; updated_at: string; version: number;
};

export type ProfileSummary = {
  id: string; name: string; is_default: boolean; products_count: number; variants_count: number; locations_count: number;
  zones: string[]; rates_count: number; version: number;
};

export type LocationInfo = { id: string; name: string; country: string; address: string[]; latitude: number | null; longitude: number | null; is_active: boolean };

export type Area = {
  id?: string; name: string; kind: "radius" | "polygon" | "codes"; radius_km: string | null; polygon: [number, number][];
  codes: string[]; price: string; min_order: string; free_over: string | null;
};

export type SlotDef = { days: number[]; start: string; end: string; capacity: number };

export type Schedule = { slots: SlotDef[]; same_day_cutoff: string; lead_days: number; days_ahead: number; blackout_dates: string[] };

export type LocalDelivery = {
  location: LocationInfo; enabled: boolean; instructions: string; schedule: Schedule; areas: Area[]; currency: string; version: number;
};

export type DayAvailability = { date: string; slots: { key: string; start: string; end: string; capacity: number; remaining: number; available: boolean }[] };

export type Pickup = { location: LocationInfo; enabled: boolean; ready_time: string; instructions: string };

export type Package = {
  id: string; name: string; type: "box" | "envelope" | "soft_package"; length: number; width: number; height: number;
  unit: "cm" | "in"; weight: string; is_default: boolean;
};

export const readyTimes = ["1h", "2h", "4h", "24h", "2d", "5d"] as const;

export const newRate = (): Rate => ({ name: "", type: "flat", price: "", min: null, max: null, free_over: null, transit: "", description: "" });

// profileBody keeps only what the API accepts (it rejects unknown fields).
export function profileBody(p: Profile) {
  return {
    name: p.name, version: p.version,
    groups: p.groups.map((g) => ({
      id: g.id, location_ids: g.location_ids,
      zones: g.zones.map((z) => ({
        id: z.id, name: z.name, countries: z.countries.map((c) => ({ code: c.code, provinces: c.provinces ?? [] })),
        rates: z.rates.map((r) => ({ id: r.id, name: r.name, type: r.type, price: r.price, min: r.min || null, max: r.max || null,
          free_over: r.free_over || null, transit: r.transit, description: r.description })),
      })),
    })),
  };
}

export function localDeliveryBody(d: LocalDelivery) {
  return {
    enabled: d.enabled, instructions: d.instructions, version: d.version,
    latitude: d.location.latitude, longitude: d.location.longitude,
    schedule: d.schedule,
    areas: d.areas.map((a) => ({ id: a.id, name: a.name, kind: a.kind, radius_km: a.kind === "radius" ? a.radius_km : null,
      polygon: a.kind === "polygon" ? a.polygon : [], codes: a.kind === "codes" ? a.codes : [], price: a.price, min_order: a.min_order,
      free_over: a.free_over || null })),
  };
}
