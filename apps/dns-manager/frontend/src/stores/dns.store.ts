import { create } from "zustand";
import type { Zone, DNSRecord } from "../lib/types";
import { getDNSAPI } from "../lib/client";

interface DNSState {
  zones: Zone[];
  selectedZone: Zone | null;
  records: DNSRecord[];
  expandedNodes: Set<string>;
  recordFilter: string;
  isLoading: boolean;

  fetchZones: () => Promise<void>;
  selectZone: (zone: Zone) => Promise<void>;
  fetchRecords: (zoneId: string) => Promise<void>;
  toggleNode: (nodeId: string) => void;
  setRecordFilter: (filter: string) => void;
  reset: () => void;
}

export const useDNSStore = create<DNSState>((set, get) => ({
  zones: [],
  selectedZone: null,
  records: [],
  expandedNodes: new Set<string>(),
  recordFilter: "",
  isLoading: false,

  fetchZones: async () => {
    set({ isLoading: true });
    try {
      const zones = await getDNSAPI().listZones();
      set({ zones, isLoading: false });
    } catch {
      set({ isLoading: false });
    }
  },

  selectZone: async (zone) => {
    set({ selectedZone: zone, records: [], recordFilter: "", isLoading: true });
    try {
      const records = await getDNSAPI().listRecords(zone.id);
      set({ records, isLoading: false });

      // Auto-expand the zone node
      const expanded = new Set(get().expandedNodes);
      expanded.add(zone.id);
      set({ expandedNodes: expanded });
    } catch {
      set({ isLoading: false });
    }
  },

  fetchRecords: async (zoneId) => {
    set({ isLoading: true });
    try {
      const records = await getDNSAPI().listRecords(zoneId);
      set({ records, isLoading: false });
    } catch {
      set({ isLoading: false });
    }
  },

  toggleNode: (nodeId) => {
    const expanded = new Set(get().expandedNodes);
    if (expanded.has(nodeId)) {
      expanded.delete(nodeId);
    } else {
      expanded.add(nodeId);
    }
    set({ expandedNodes: expanded });
  },

  setRecordFilter: (filter) => set({ recordFilter: filter }),

  reset: () =>
    set({
      zones: [],
      selectedZone: null,
      records: [],
      expandedNodes: new Set(),
      recordFilter: "",
      isLoading: false,
    }),
}));
