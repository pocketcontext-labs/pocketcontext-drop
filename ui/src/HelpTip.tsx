import { useId, useState } from "react";
import { HelpCircle } from "lucide-react";

export default function HelpTip({
  topic,
  children,
}: {
  topic: string;
  children: string;
}) {
  const id = useId();
  const [open, setOpen] = useState(false);
  return (
    <span className="help-tip-wrap">
      <button
        type="button"
        className="help-tip"
        aria-label={`Help with ${topic}`}
        aria-expanded={open}
        aria-controls={id}
        onClick={() => setOpen(!open)}
        onKeyDown={(event) => {
          if (event.key === "Escape") setOpen(false);
        }}
      >
        <HelpCircle size={15} aria-hidden="true" />
      </button>
      <span id={id} className="help-answer" hidden={!open}>
        {children}
      </span>
    </span>
  );
}
