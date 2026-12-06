import { useEffect, useState } from "react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import * as api from "../api/client";

// useDebounced returns value once it has stopped changing for ms.
function useDebounced<T>(value: T, ms: number): T {
  const [v, setV] = useState(value);
  useEffect(() => {
    const t = setTimeout(() => setV(value), ms);
    return () => clearTimeout(t);
  }, [value, ms]);
  return v;
}

// WingetPicker searches the winget community catalog as you type and
// selects a package. The selected package is shown above the search box.
export function WingetPicker({
  selected,
  onSelect,
}: {
  selected: api.WingetPackage | null;
  onSelect: (p: api.WingetPackage) => void;
}) {
  const [query, setQuery] = useState("");
  const q = useDebounced(query.trim(), 250);
  const search = useQuery({
    queryKey: ["winget-search", q],
    queryFn: () => api.searchWinget(q),
    enabled: q.length >= 2,
    placeholderData: keepPreviousData,
    staleTime: 5 * 60_000,
    retry: false,
  });
  const results = q.length >= 2 ? (search.data?.packages ?? []) : [];

  return (
    <div className="winget-picker">
      {selected && (
        <div className="winget-selected">
          <div>
            <strong>{selected.name}</strong>{" "}
            <span className="mono muted">{selected.id}</span>
          </div>
          <div className="muted">
            {selected.publisher}
            {selected.version && ` · latest ${selected.version}`}
          </div>
        </div>
      )}
      <input
        type="search"
        value={query}
        onChange={(e) => setQuery(e.target.value)}
        placeholder={selected ? "Search for another package…" : "Search winget, e.g. chrome, 7zip, vscode"}
        aria-label="Search winget packages"
        autoFocus={!selected}
      />
      {q.length >= 2 && (
        <div className="winget-results" role="listbox" aria-label="winget packages">
          {search.isFetching && results.length === 0 && (
            <p className="muted">
              Searching… (the first search downloads the winget catalog and can take a few seconds)
            </p>
          )}
          {search.error && <p className="error">{(search.error as Error).message}</p>}
          {search.isSuccess && !search.isFetching && results.length === 0 && (
            <p className="muted">No packages match “{q}”.</p>
          )}
          {results.map((p) => (
            <button
              key={p.id}
              type="button"
              role="option"
              aria-selected={selected?.id === p.id}
              className={selected?.id === p.id ? "winget-result active" : "winget-result"}
              onClick={() => {
                onSelect(p);
                setQuery("");
              }}
            >
              <span className="winget-result-main">
                <strong>{p.name}</strong> <span className="mono muted">{p.id}</span>
              </span>
              <span className="winget-result-meta muted">
                {p.publisher}
                {p.version && ` · ${p.version}`}
                {p.tags && p.tags.length > 0 && ` · ${p.tags.slice(0, 4).join(", ")}`}
              </span>
            </button>
          ))}
          {search.data && results.length > 0 && (
            <p className="muted winget-foot">
              {results.length} best matches of {search.data.catalog.packages.toLocaleString()} packages in
              the winget catalog.
            </p>
          )}
        </div>
      )}
    </div>
  );
}
