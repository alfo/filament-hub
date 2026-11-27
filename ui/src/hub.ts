import type { ModuleHost } from "@prusa/connect-ui/slots";

import { bind, type components } from "./client/index";

export type Booking = components["schemas"]["Booking"];
export type Spool = components["schemas"]["Spool"];

/** An edit to a spool: each field is optional. */
export interface SpoolChange {
  location?: string;
  archived?: boolean;
  remaining_g?: number;
}

export interface Status {
  spoolman: string;
  spoolman_error?: string;
  devices:
    | {
        id: string;
        name?: string;
        driver?: string;
        mode: string;
        line: string;
        tools: {
          id: string;
          key?: string;
          material?: string;
          remain_percent?: number;
          spool?: Spool;
        }[];
      }[]
    | null;
  open:
    | {
        id: string;
        device: string;
        name?: string;
        started: string;
        mm_so_far: number;
      }[]
    | null;
  waiting: number;
}

/** The module's routes, bound onto the client the host handed over. */
export const hubOn = (host: ModuleHost) => {
  const routes = bind(host.client);

  return {
    status: async (signal?: AbortSignal) =>
      (await routes.readStatus({}, signal)) as unknown as Status,
    bookings: async (signal?: AbortSignal) =>
      (await routes.listBookings({}, signal)).bookings,
    spools: async (signal?: AbortSignal) =>
      (await routes.listSpools({}, signal)).spools,
    line: async (id: string, signal?: AbortSignal) =>
      (await routes.readDeviceLine({ path: { id } }, signal)).line,
    assign: async (id: string, spoolId: number) =>
      routes.assignBooking({ path: { id }, body: { spool_id: spoolId } }),
    editSpool: async (id: number, change: SpoolChange) =>
      routes.updateSpool({ path: { id }, body: change }),
  };
};
