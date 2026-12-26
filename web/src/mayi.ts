import { type Client, type Subject, createClient, refusalIn } from "@shutthegoatup/mayi";
import { createMayI } from "@shutthegoatup/mayi-react";
import { type QueryClient, useQueries } from "@tanstack/react-query";
import { fetchClient } from "@/client";
import { catalogue } from "@/mayi.gen";

type Actions = typeof catalogue;
export type Action = keyof Actions;

let person: Subject | undefined;

// askAs says whose checks they are, as the server's session names them.
export function askAs(user: number | undefined) {
  person = user === undefined ? undefined : { type: "user", id: String(user) };
}

// An organisation answers only for itself, at its own address, so each has a client.
const clients = new Map<string, Client<Actions>>();

function clientOf(org: string) {
  const had = clients.get(org);
  if (had) return had;
  const made = createClient({ catalogue, subject: () => person, url: `${location.origin}/o/${encodeURIComponent(org)}/api/v1/access/evaluations` });
  clients.set(org, made);
  return made;
}

const client: Client<Actions> = { catalogue, subject: () => person, check: (action, resource) => clientOf(resource.id).check(action, resource) };

export const { MayIProvider, MayI, useMayI, queries } = createMayI(client, "org");

// useAllowed is whether the answer is yes: no answer is not.
export function useAllowed(action: Action): boolean {
  return useMayI(action)?.allowed === true;
}

const minute = 60_000;

// useAnswers keeps every answer current for the pages inside org, in one request, and says
// whether they are in, so that a page isn't drawn without what they then add to it. A
// request that failed counts as in: what has no answer stays hidden.
export function useAnswers(org: string): boolean {
  return useQueries({
    queries: (Object.keys(catalogue) as Action[]).map((action) => ({ ...queries.check(action, { type: "org", id: org }), refetchInterval: minute })),
    combine: (answers) => answers.every((a) => a.isFetched || a.failureCount > 0),
  });
}

// keepCurrent has the checks asked again whenever the API refuses what a page offered, and
// returns what stops it.
export function keepCurrent(cache: QueryClient): () => void {
  cache.setQueryDefaults(queries.all, { staleTime: minute });
  const again = {
    async onResponse({ response }: { response: Response }) {
      if (await refusalIn(response)) void cache.invalidateQueries({ queryKey: queries.all });
    },
  };
  fetchClient.use(again);
  return () => fetchClient.eject(again);
}
