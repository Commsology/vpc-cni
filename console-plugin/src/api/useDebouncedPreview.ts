import { useEffect, useRef, useState } from 'react';

const PREVIEW_DELAY_MS = 500;

interface PreviewResponse<R> {
  data?: R | null;
  error?: { message?: string } | null;
}

export interface DebouncedPreview<R> {
  result: R | null;
  unavailable: string | null;
  loading: boolean;
  // True from the moment the candidate changes until its answer has arrived.
  pending: boolean;
}

// Asks for a preview 500 ms after the candidate stops changing. `key` stands
// for the candidate: the call is repeated only when it changes. An answer to
// an older candidate is dropped.
export function useDebouncedPreview<C, R>(
  candidate: C | null,
  key: string,
  fetchPreview: (candidate: C) => Promise<PreviewResponse<R>>,
): DebouncedPreview<R> {
  const [result, setResult] = useState<R | null>(null);
  const [unavailable, setUnavailable] = useState<string | null>(null);
  const [loading, setLoading] = useState(false);
  const [settledKey, setSettledKey] = useState('');
  const seqRef = useRef(0);

  useEffect(() => {
    seqRef.current += 1;
    const seq = seqRef.current;
    if (!candidate) {
      setResult(null);
      setUnavailable(null);
      setLoading(false);
      return;
    }
    const timer = setTimeout(async () => {
      setLoading(true);
      const res = await fetchPreview(candidate);
      if (seq !== seqRef.current) return;
      setLoading(false);
      setSettledKey(key);
      if (res.error || !res.data) {
        setResult(null);
        setUnavailable(res.error?.message || 'No answer from the preview service.');
      } else {
        setResult(res.data);
        setUnavailable(null);
      }
    }, PREVIEW_DELAY_MS);
    return () => clearTimeout(timer);
    // key stands for candidate: it changes only when the content does.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key]);

  return { result, unavailable, loading, pending: !!candidate && settledKey !== key };
}
