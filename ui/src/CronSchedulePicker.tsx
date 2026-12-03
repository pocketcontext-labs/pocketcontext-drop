import { useMemo, useState } from "react";
import {
  buildCron,
  detectCadence,
  formatRunChip,
  pad2,
  previewCron,
  timezoneOptions,
  WEEKDAY_OPTIONS,
  type CadenceMode,
} from "./cron";

interface CronSchedulePickerProps {
  cronExpr: string;
  timezone: string;
  onChange: (next: { cronExpr: string; timezone: string }) => void;
  disabled?: boolean;
  allowHourly?: boolean;
  idPrefix?: string;
}

export function CronSchedulePicker({
  cronExpr,
  timezone,
  onChange,
  disabled = false,
  allowHourly = true,
  idPrefix = "cron",
}: CronSchedulePickerProps) {
  const detected = useMemo(
    () => detectCadence(cronExpr, allowHourly),
    [cronExpr, allowHourly],
  );
  // Explicit mode override lets users click "Custom cron" without immediately
  // snapping back when their expression still happens to match a preset.
  const [explicitMode, setExplicitMode] = useState<CadenceMode | null>(null);
  const mode: CadenceMode = explicitMode ?? detected.mode;

  const tzOptions = useMemo(() => timezoneOptions(timezone), [timezone]);
  const preview = useMemo(
    () => previewCron(cronExpr, timezone, 3),
    [cronExpr, timezone],
  );

  const modes: { id: CadenceMode; label: string }[] = allowHourly
    ? [
        { id: "hourly", label: "Hourly" },
        { id: "every6h", label: "Every 6 hours" },
        { id: "daily", label: "Daily" },
        { id: "weekly", label: "Weekly" },
        { id: "custom", label: "Custom" },
      ]
    : [
        { id: "daily", label: "Daily" },
        { id: "every6h", label: "Every 6 hours" },
        { id: "weekly", label: "Weekly" },
        { id: "custom", label: "Custom" },
      ];

  function selectMode(nextMode: CadenceMode) {
    if (nextMode === "custom") {
      setExplicitMode("custom");
      return;
    }
    setExplicitMode(null);
    const nextCadence = {
      mode: nextMode,
      minute: detected.minute,
      hour: nextMode === "daily" || nextMode === "weekly" ? detected.hour : 0,
      weekday: detected.weekday,
    };
    onChange({ cronExpr: buildCron(nextCadence, cronExpr), timezone });
  }

  function updateTime(hhmm: string) {
    const match = /^(\d{1,2}):(\d{2})$/.exec(hhmm.trim());
    if (!match) return;
    const hour = Math.max(0, Math.min(23, Number(match[1])));
    const minute = Math.max(0, Math.min(59, Number(match[2])));
    setExplicitMode(null);
    onChange({
      cronExpr: buildCron({ ...detected, mode, hour, minute }, cronExpr),
      timezone,
    });
  }

  function updateMinute(raw: string) {
    const minute = Math.max(0, Math.min(59, Number(raw) || 0));
    setExplicitMode(null);
    onChange({
      cronExpr: buildCron({ ...detected, mode, minute }, cronExpr),
      timezone,
    });
  }

  function updateWeekday(raw: string) {
    const weekday = Math.max(0, Math.min(6, Number(raw) || 0));
    setExplicitMode(null);
    onChange({
      cronExpr: buildCron({ ...detected, mode: "weekly", weekday }, cronExpr),
      timezone,
    });
  }

  const timeValue = `${pad2(detected.hour)}:${pad2(detected.minute)}`;

  return (
    <div className="cron-picker">
      <div className="cron-field">
        <span className="cron-label" id={`${idPrefix}-cadence-label`}>
          Repeat
        </span>
        <div
          className="cron-segmented"
          role="group"
          aria-labelledby={`${idPrefix}-cadence-label`}
        >
          {modes.map((m) => (
            <button
              key={m.id}
              type="button"
              className={mode === m.id ? "cron-seg active" : "cron-seg"}
              aria-pressed={mode === m.id}
              disabled={disabled}
              onClick={() => selectMode(m.id)}
            >
              {m.label}
            </button>
          ))}
        </div>
      </div>

      <div className={mode === "weekly" ? "cron-grid cron-grid-3" : "cron-grid"}>
        {mode === "weekly" && (
          <label className="cron-field">
            Day of week
            <select
              value={detected.weekday}
              disabled={disabled}
              onChange={(e) => updateWeekday(e.target.value)}
            >
              {WEEKDAY_OPTIONS.map((w) => (
                <option key={w.value} value={w.value}>
                  {w.label}
                </option>
              ))}
            </select>
          </label>
        )}

        {(mode === "daily" || mode === "weekly") && (
          <label className="cron-field">
            Time
            <input
              type="time"
              value={timeValue}
              disabled={disabled}
              onChange={(e) => updateTime(e.target.value)}
            />
          </label>
        )}

        {(mode === "hourly" || mode === "every6h") && (
          <label className="cron-field">
            Minute past the hour
            <select
              value={detected.minute}
              disabled={disabled}
              onChange={(e) => updateMinute(e.target.value)}
            >
              {[0, 5, 10, 15, 20, 30, 45].includes(detected.minute)
                ? null
                : (
                    <option value={detected.minute}>
                      :{pad2(detected.minute)}
                    </option>
                  )}
              {[0, 5, 10, 15, 20, 30, 45].map((m) => (
                <option key={m} value={m}>
                  :{pad2(m)}
                </option>
              ))}
            </select>
          </label>
        )}

        {mode === "custom" && (
          <div className="cron-field">
            <label htmlFor={`${idPrefix}-expr`}>Cron expression</label>
            <input
              id={`${idPrefix}-expr`}
              className="mono"
              value={cronExpr}
              disabled={disabled}
              placeholder="0 3 * * *"
              onChange={(e) =>
                onChange({ cronExpr: e.target.value, timezone })
              }
              required
            />
            {preview.valid && preview.summary && (
              <span className="cron-hint">{preview.summary}</span>
            )}
          </div>
        )}

        <label className="cron-field">
          Timezone
          <select
            value={timezone}
            disabled={disabled}
            onChange={(e) => onChange({ cronExpr, timezone: e.target.value })}
          >
            {tzOptions.map((tz) => (
              <option key={tz.value} value={tz.value}>
                {tz.label}
              </option>
            ))}
          </select>
        </label>
      </div>

      <div
        className={
          preview.valid ? "cron-preview" : "cron-preview cron-preview-invalid"
        }
      >
        {preview.valid ? (
          <>
            <div className="cron-runs">
              <strong className="cron-runs-title">Next runs</strong>
              {preview.runs.map((d) => (
                <span className="cron-run-chip" key={d.getTime()}>
                  {formatRunChip(d, timezone)}
                </span>
              ))}
            </div>
            {mode === "custom" && (
              <code className="cron-expr-badge">{cronExpr.trim()}</code>
            )}
          </>
        ) : (
          <span role="alert">{preview.error}</span>
        )}
      </div>
    </div>
  );
}
