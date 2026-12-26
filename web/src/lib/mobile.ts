import { useEffect, useState } from "react";

const query = "(max-width: 767px)";

/** True on phone-sized screens (below Tailwind's md breakpoint). */
export function useIsMobile() {
  const [m, setM] = useState(() => typeof window !== "undefined" && window.matchMedia(query).matches);
  useEffect(() => {
    const mq = window.matchMedia(query);
    const on = () => setM(mq.matches);
    mq.addEventListener("change", on);
    return () => mq.removeEventListener("change", on);
  }, []);
  return m;
}
