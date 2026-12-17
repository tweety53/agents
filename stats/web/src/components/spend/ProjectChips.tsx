// The Project chips the spend views share: All, then each listed project. The
// selected project keeps its chip when the window does not list it.
import type { ReactNode } from "react";
import { projectLabel } from "../../lib/projectLabel";
import { Chip, ChipGroup } from "../Chip";

export function ProjectChips({ listed, selected, onSelect }: { listed: { key: string; count?: ReactNode }[]; selected: string | null; onSelect: (project: string | null) => void }) {
  const shown = selected && !listed.some((p) => p.key === selected) ? [...listed, { key: selected, count: undefined }] : listed;
  return (
    <ChipGroup name="Project">
      <Chip on={selected === null} onClick={() => onSelect(null)}>
        All
      </Chip>
      {shown.map(({ key, count }) => (
        <Chip key={key} on={selected === key} onClick={() => onSelect(key)} title={key}>
          {projectLabel(key)}
          {count !== undefined && <span className="lb-c">{count}</span>}
        </Chip>
      ))}
    </ChipGroup>
  );
}
