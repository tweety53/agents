// The run page's closed-by-default Details section: Decisions, Timeline and Stage runs.
import { useState, type ReactNode } from "react";

export function DetailsSection({ children }: { children: ReactNode }) {
  const [open, setOpen] = useState(false);
  return (
    <section className="lb-details" aria-label="Details">
      <div className="lb-panel">
        <div className="lb-panel-h">
          <span>Details</span>
          <button type="button" className="lb-fchip" aria-expanded={open} onClick={() => setOpen(!open)}>
            {open ? "Hide" : "Show"}
          </button>
        </div>
      </div>
      {open && children}
    </section>
  );
}
