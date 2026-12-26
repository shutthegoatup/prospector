import { createContext, useContext } from "react";

// The organisation whose page is open; the layout provides it once it has been read. What
// the person looking may do there is asked with <MayI> and useMayI (mayi.ts).
export type Session = { org: string };

export const SessionContext = createContext<Session>({ org: "" });

export function useSession() {
  return useContext(SessionContext);
}
