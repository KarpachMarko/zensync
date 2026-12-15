import { useQuery } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import { api, trackTarget, type Track } from "@/lib/api";

export function TrackArtists({ track }: { track: Track }) {
  const ref = useRef<HTMLSpanElement>(null);
  const [visible, setVisible] = useState(false);
  const deezer = !track.provider || track.provider === "deezer";
  const needsCredits = deezer && !track.contributors?.length;
  useEffect(() => {
    if (!needsCredits || !ref.current) return;
    const observer = new IntersectionObserver(([entry]) => setVisible(entry.isIntersecting));
    observer.observe(ref.current);
    return () => observer.disconnect();
  }, [needsCredits]);

  const target = trackTarget(track);
  const details = useQuery({
    queryKey: ["api", "track-credits", target],
    enabled: needsCredits && visible,
    queryFn: async ({ signal }) => {
      const tracks = await api<Track[]>("/search?provider=deezer&q=" + encodeURIComponent(target), "GET", undefined, undefined, signal);
      return tracks.find(item => item.id === track.id)?.contributors ?? [];
    },
    staleTime: Infinity,
    retry: false,
  });
  const credits = needsCredits ? details.data : track.contributors;
  const names = new Set([track.artist.name.trim()]);
  if (deezer) {
    for (const artist of credits ?? []) {
      if (artist.name.trim()) names.add(artist.name.trim());
    }
  }
  return <span ref={ref}>{[...names].filter(Boolean).join(", ")}</span>;
}
