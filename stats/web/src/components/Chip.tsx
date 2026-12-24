// Chip is the filter chip: a toggle button styled by `lb-fchip`, pressed when
// its value is the group's selection. ChipGroup is the labelled `lb-fgroup`
// a row of chips sits in.
import type { ReactNode } from "react";

export function Chip({ on, onClick, title, disabled, children }: { on: boolean; onClick: () => void; title?: string; disabled?: boolean; children: ReactNode }) {
  return (
    <button type="button" className="lb-fchip" aria-pressed={on} onClick={onClick} title={title} disabled={disabled}>
      {children}
    </button>
  );
}

export function ChipGroup({ name, children }: { name: string; children: ReactNode }) {
  return (
    <span className="lb-fgroup" role="group" aria-label={name}>
      <span className="lb-fl">{name}</span>
      {children}
    </span>
  );
}
