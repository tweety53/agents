// RangeStepper is the Range control Reviewer findings and Daily costs share:
// a button per range length, then earlier/later steps by that length, never
// past now (back 0), around the window's own label.
export interface RangeStepperProps<D extends number> {
  ranges: readonly D[];
  days: D;
  back: number;
  label: string;
  onDays: (d: D) => void;
  onBack: (back: number) => void;
}

export function RangeStepper<D extends number>({ ranges, days, back, label, onDays, onBack }: RangeStepperProps<D>) {
  return (
    <div className="dynamics-bar" role="group" aria-label="Range">
      <span className="dynamics-lbl">Range</span>
      {ranges.map((d) => (
        <button
          key={d}
          type="button"
          aria-pressed={days === d}
          onClick={() => {
            onDays(d);
            onBack(0);
          }}
        >
          {d} days
        </button>
      ))}
      <button type="button" aria-label="Earlier" onClick={() => onBack(back + 1)}>
        ‹
      </button>
      <span className="dynamics-sub dynamics-inline">{label}</span>
      <button type="button" aria-label="Later" disabled={back === 0} onClick={() => onBack(back - 1)}>
        ›
      </button>
    </div>
  );
}
