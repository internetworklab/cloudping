import { useQuery } from "@tanstack/react-query";
import { listSources } from "./task-client";

// Shared across the composer and the result views; one fetch per minute.
export function useSources() {
  return useQuery({ queryKey: ["sources"], queryFn: () => listSources(), staleTime: 60_000 });
}

