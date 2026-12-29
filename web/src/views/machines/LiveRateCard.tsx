// Fleet 5-second live throughput card (FleetOverview.tsx, #36157):
// 3m / 10m / 30m sliding window selector, output TPS / rolling 60s TPM / approximate RPM toggle,
// interactive 5s-bucket series chart, and compact per-computer / per-model splits.
// Lives in the Machines lazy chunk alongside FleetOverview and uses fleet.css.
import { memo, useMemo, useState } from "react";
import { t } from "../../i18n";
import {
  formatRateAxis,
  formatRpm,
  formatTpm,
  formatTps,
  hasLiveTotalTokensSupport,
  LIVE_RATE_WINDOWS,
  type LiveRateReport,
  type LiveRateWindow,
} from "../../lib/live-rate";
import { clockTicks, hm, localOffset, scale, yAxis } from "../../lib/machine-detail";
import { percentText } from "../../lib/tokens";
import { useWidth } from "../../lib/use-width";

export type LiveRateMetric = "tps" | "tpm" | "rpm";

const H = 124;
const AXIS_W = 52;
const AXIS_H = 20;
const TOP = 6;
const EMPTY_SERIES: number[] = [];

/** "14:05:35" on the local clock for a 5s bucket hover readout. */
function hms(tSec: number, tz = localOffset(tSec * 1000)): string {
  const local = ((Math.floor(tSec + tz) % 86400) + 86400) % 86400;
  const hh = Math.floor(local / 3600);
  const mm = Math.floor((local % 3600) / 60);
  const ss = local % 60;
  return `${String(hh).padStart(2, "0")}:${String(mm).padStart(2, "0")}:${String(ss).padStart(2, "0")}`;
}

function liveTicks(t0: number, t1: number, max: number): number[] {
  const span = Math.max(1, t1 - t0);
  const step = [60, 120, 180, 300, 600, 900].find((s) => span / s <= max) ?? 600;
  return clockTicks(t0, t1, step);
}

const LiveSeriesLayer = memo(function LiveSeriesLayer({
  values,
  t0,
  t1,
  step,
  W,
  top,
  color,
  dashed = false,
  fillOpacity = 0.12,
  strokeWidth = 1.8,
  seriesId,
}: {
  values: number[];
  t0: number;
  t1: number;
  step: number;
  W: number;
  top: number;
  color: string;
  dashed?: boolean;
  fillOpacity?: number;
  strokeWidth?: number;
  seriesId?: string;
}) {
  if (!values.length || W <= 0) return null;
  const x = scale(t0, t1, 0, W);
  const y = scale(0, top, H, TOP);
  const mid = (i: number) => x(t0 + (i + 0.5) * step);
  if (values.length === 1) {
    return <circle cx={mid(0)} cy={y(values[0])} r={2} fill={color} data-live-series={seriesId} />;
  }
  const pts = values.map((v, i) => `${mid(i).toFixed(1)},${y(v).toFixed(1)}`).join(" ");
  const firstX = mid(0).toFixed(1);
  const lastX = mid(values.length - 1).toFixed(1);
  return (
    <g data-live-series={seriesId}>
      <polygon points={`${firstX},${H} ${pts} ${lastX},${H}`} fill={color} fillOpacity={fillOpacity} />
      <polyline
        points={pts}
        fill="none"
        stroke={color}
        strokeWidth={strokeWidth}
        strokeDasharray={dashed ? "4 3" : undefined}
        strokeLinejoin="round"
        strokeLinecap="round"
      />
    </g>
  );
});

function NestedTpmBar({
  totalVal,
  nonCacheVal,
  maxTotal,
}: {
  totalVal: number;
  nonCacheVal: number;
  maxTotal: number;
}) {
  const outerPct = totalVal > 0 ? Math.max(3, Math.round((totalVal / maxTotal) * 100)) : 0;
  const innerPct = totalVal > 0 && nonCacheVal > 0
    ? Math.min(100, Math.max(4, Math.round((nonCacheVal / totalVal) * 100)))
    : 0;
  return (
    <span className="fl-split-bar" data-live-nested-bar>
      <i className="fl-split-bar-total" style={{ width: `${outerPct}%`, background: "var(--accent)" }}>
        {innerPct > 0 && <b className="fl-split-bar-noncache" style={{ width: `${innerPct}%` }} />}
      </i>
    </span>
  );
}

export function LiveRateCard({
  report,
  window,
  onWindow,
  metric,
  onMetric,
  machineIds,
  color,
  onMachine,
}: {
  report: LiveRateReport;
  window: LiveRateWindow;
  onWindow: (w: LiveRateWindow) => void;
  metric: LiveRateMetric;
  onMetric: (m: LiveRateMetric) => void;
  machineIds: Set<string>;
  color: Map<string, string>;
  onMachine: (id: string) => void;
}) {
  const [hoverIdx, setHoverIdx] = useState<number | null>(null);
  const [nonCacheOnly, setNonCacheOnly] = useState(false);
  const [box, width] = useWidth<HTMLDivElement>();

  const hasTotalTpm = hasLiveTotalTokensSupport(report);
  const activeMetric: LiveRateMetric = metric === "tpm" && !hasTotalTpm ? "tps" : metric;
  const metricOptions: readonly LiveRateMetric[] = hasTotalTpm ? (["tps", "tpm", "rpm"] as const) : (["tps", "rpm"] as const);

  const totalTpmValues = report.total_tpm_points ?? EMPTY_SERIES;
  const nonCacheTpmValues = report.non_cache_tpm_points ?? EMPTY_SERIES;
  const cacheHitValues = report.cache_hit_points;

  const values = activeMetric === "tps"
    ? report.points
    : activeMetric === "rpm"
      ? report.rpm_points
      : nonCacheOnly
        ? nonCacheTpmValues
        : totalTpmValues;

  const step = report.bucket_seconds || 5;
  const t0 = report.series_started_at;
  const t1 = report.series_ended_at > t0 ? report.series_ended_at : t0 + Math.max(1, values.length) * step;
  const max = useMemo(() => {
    if (activeMetric === "tpm") {
      return nonCacheOnly
        ? Math.max(0, ...nonCacheTpmValues)
        : Math.max(0, ...totalTpmValues, ...nonCacheTpmValues);
    }
    return Math.max(0, ...values);
  }, [activeMetric, nonCacheOnly, nonCacheTpmValues, totalTpmValues, values]);

  const axis = useMemo(() => yAxis(Math.max(1, max)), [max]);
  const W = Math.max(0, width - AXIS_W);
  const x = scale(t0, t1, 0, W);
  const y = scale(0, axis.top, H, TOP);
  const ticks = useMemo(() => liveTicks(t0, t1, W < 320 ? 3 : 5), [t0, t1, W]);
  const accent = activeMetric === "tps" ? "var(--usage-output)" : "var(--accent)";
  const hasActivity = max > 0;

  const idx = hoverIdx !== null && hoverIdx >= 0 && hoverIdx < values.length ? hoverIdx : null;
  const hoverT = idx !== null ? t0 + idx * step : null;
  const hoverX = idx !== null ? x(t0 + (idx + 0.5) * step) : null;

  const shownTps = idx !== null ? (report.points[idx] ?? 0) : report.latest_tps;
  const shownRpm = idx !== null ? (report.rpm_points[idx] ?? 0) : report.latest_rpm;
  const shownTotalTpm = idx !== null ? (totalTpmValues[idx] ?? 0) : (report.latest_total_tpm ?? 0);
  const shownNonCacheTpm = idx !== null ? (nonCacheTpmValues[idx] ?? 0) : (report.latest_non_cache_tpm ?? 0);
  const shownCacheHit = idx !== null ? (cacheHitValues?.[idx] ?? null) : (report.latest_cache_hit_rate ?? null);
  const shownSessions = idx !== null ? (report.sessions[idx] ?? 0) : report.active_sessions;
  const isLive = report.state === "live";

  const primaryText = activeMetric === "tps"
    ? t("machines-usage.live_tps_value", { n: formatTps(shownTps) })
    : activeMetric === "rpm"
      ? t("machines-usage.live_rpm_value", { n: formatRpm(shownRpm) })
      : t("machines-usage.live_tpm_value", { n: formatTpm(shownTotalTpm) });

  const secondaryText = activeMetric === "tps"
    ? t("machines-usage.live_rpm_value", { n: formatRpm(shownRpm) })
    : activeMetric === "rpm"
      ? t("machines-usage.live_tps_value", { n: formatTps(shownTps) })
      : "";

  const avgText = activeMetric === "tps"
    ? t("machines-usage.live_tps_value", { n: formatTps(report.avg_tps) })
    : activeMetric === "rpm"
      ? t("machines-usage.live_rpm_value", { n: formatRpm(report.avg_rpm) })
      : t("machines-usage.live_tpm_short", { n: formatTpm(report.avg_total_tpm ?? 0) });

  const nonCachePillText = t("machines.fleet_live_non_cache_pill", {
    value: t("machines-usage.live_tpm_short", { n: formatTpm(shownNonCacheTpm) }),
  });

  const machineRows = useMemo(() => {
    return report.machines
      .filter((m) => machineIds.has(m.machine) && m.supported)
      .slice()
      .sort((a, b) => {
        if (activeMetric === "tpm") {
          const aSup = Boolean(a.total_tokens_supported);
          const bSup = Boolean(b.total_tokens_supported);
          if (aSup !== bSup) return aSup ? -1 : 1;
          const av = a.latest_total_tpm ?? 0;
          const bv = b.latest_total_tpm ?? 0;
          if (bv !== av) return bv - av;
          if ((b.total_tokens ?? 0) !== (a.total_tokens ?? 0)) return (b.total_tokens ?? 0) - (a.total_tokens ?? 0);
          return a.machine.localeCompare(b.machine);
        }
        const av = activeMetric === "tps" ? a.latest_tps : a.latest_rpm;
        const bv = activeMetric === "tps" ? b.latest_tps : b.latest_rpm;
        if (bv !== av) return bv - av;
        if (b.output !== a.output) return b.output - a.output;
        return a.machine.localeCompare(b.machine);
      });
  }, [report.machines, machineIds, activeMetric]);

  const modelRows = useMemo(() => {
    return report.models
      .slice()
      .sort((a, b) => {
        if (activeMetric === "tpm") {
          const aSup = Boolean(a.total_tokens_supported);
          const bSup = Boolean(b.total_tokens_supported);
          if (aSup !== bSup) return aSup ? -1 : 1;
          const av = a.total_tpm ?? 0;
          const bv = b.total_tpm ?? 0;
          if (bv !== av) return bv - av;
          return a.name.localeCompare(b.name);
        }
        const av = activeMetric === "tps" ? a.tps : a.rpm;
        const bv = activeMetric === "tps" ? b.tps : b.rpm;
        if (bv !== av) return bv - av;
        return a.name.localeCompare(b.name);
      })
      .slice(0, 5);
  }, [report.models, activeMetric]);

  const maxMachineVal = Math.max(
    1e-9,
    ...machineRows.map((m) => {
      if (activeMetric === "tpm") {
        return m.total_tokens_supported ? (m.latest_total_tpm ?? 0) : 0;
      }
      return activeMetric === "tps" ? Math.max(m.latest_tps, m.avg_tps) : Math.max(m.latest_rpm, m.avg_rpm);
    }),
  );
  const maxModelVal = Math.max(
    1e-9,
    ...modelRows.map((m) => {
      if (activeMetric === "tpm") {
        return m.total_tokens_supported ? (m.total_tpm ?? 0) : 0;
      }
      return activeMetric === "tps" ? m.tps : m.rpm;
    }),
  );

  const onPointer = (e: React.PointerEvent<SVGRectElement>) => {
    if (!values.length) return;
    const rect = e.currentTarget.getBoundingClientRect();
    const frac = Math.min(1, Math.max(0, rect.width > 0 ? (e.clientX - rect.left) / rect.width : 0));
    setHoverIdx(Math.min(values.length - 1, Math.max(0, Math.floor(frac * values.length))));
  };

  const onKeyDown = (e: React.KeyboardEvent) => {
    if (!values.length) return;
    if (e.key === "ArrowLeft" || e.key === "ArrowRight") {
      e.preventDefault();
      const cur = idx ?? values.length - 1;
      const delta = (e.key === "ArrowLeft" ? -1 : 1) * (e.shiftKey ? 6 : 1);
      setHoverIdx(Math.min(values.length - 1, Math.max(0, cur + delta)));
    } else if (e.key === "Escape") {
      setHoverIdx(null);
    }
  };

  const metricLabel = (m: LiveRateMetric) =>
    m === "tps"
      ? t("machines.fleet_col_tps")
      : m === "tpm"
        ? t("machines.fleet_col_tpm")
        : t("machines.fleet_col_rpm");

  return (
    <section className="fl-card fl-live" data-fleet-live-rate>
      <div className="fl-live-head">
        <div className="fl-live-title-group">
          <i aria-hidden className={isLive ? "fl-live-dot fl-live-dot-active" : "fl-live-dot"} />
          <h3>{t("machines.fleet_live_title")}</h3>
          <span className="fl-live-state" data-live-state={report.state}>
            {t(isLive ? "machines.fleet_live_state_live" : "machines.fleet_live_state_idle")}
          </span>
        </div>
        <div className="fl-live-controls">
          <div className="fl-seg" role="radiogroup" aria-label={t("machines.fleet_live_metric")}>
            {metricOptions.map((m) => (
              <button
                key={m}
                type="button"
                role="radio"
                aria-checked={activeMetric === m}
                data-live-metric={m}
                className={activeMetric === m ? "fl-seg-btn fl-seg-active" : "fl-seg-btn"}
                onClick={() => onMetric(m)}
              >
                {metricLabel(m)}
              </button>
            ))}
          </div>
          <div className="fl-seg" role="radiogroup" aria-label={t("machines.fleet_live_window")}>
            {LIVE_RATE_WINDOWS.map((w) => (
              <button
                key={w}
                type="button"
                role="radio"
                aria-checked={window === w}
                data-live-window={w}
                className={window === w ? "fl-seg-btn fl-seg-active" : "fl-seg-btn"}
                onClick={() => (onWindow(w), setHoverIdx(null))}
              >
                {t(`machines.fleet_live_window_${w}`)}
              </button>
            ))}
          </div>
        </div>
      </div>

      <div className="fl-live-readout" data-live-readout-metric={activeMetric}>
        <span className="fl-live-primary" data-live-primary>{primaryText}</span>
        {activeMetric === "tpm" ? (
          <>
            <span className="fl-live-pill" data-live-non-cache>{nonCachePillText}</span>
            {shownCacheHit !== null && (
              <span className="fl-live-meta" data-live-cache-hit>
                {t("machines.fleet_live_cache_hit", { rate: percentText(shownCacheHit) })}
              </span>
            )}
          </>
        ) : (
          <span className="fl-live-secondary">{secondaryText}</span>
        )}
        <span className="fl-live-meta" data-live-avg style={idx !== null ? { visibility: "hidden" } : undefined}>
          {t("machines.fleet_live_avg", { value: avgText })}
        </span>
        {shownSessions > 0 && (
          <span className="fl-live-meta" data-live-sessions>
            {t("machines.fleet_live_sessions", { count: shownSessions })}
          </span>
        )}
        <span className="fl-live-stamp" data-live-stamp>
          {hoverT !== null ? hms(hoverT) : t("machines-metricchart.now")}
        </span>
      </div>

      {activeMetric === "tpm" && (
        <div className="fl-live-legend" data-live-tpm-legend>
          <div className="fl-live-legend-items">
            <span className="fl-live-legend-item" data-dimmed={nonCacheOnly ? true : undefined}>
              <i aria-hidden className="fl-live-swatch-solid" />
              {t("machines.fleet_live_legend_total_tpm")}
            </span>
            <span className="fl-live-legend-item">
              <i aria-hidden className="fl-live-swatch-dashed" />
              {t("machines.fleet_live_legend_non_cache_tpm")}
            </span>
          </div>
          <button
            type="button"
            className="fl-live-toggle"
            aria-pressed={nonCacheOnly}
            data-live-non-cache-only
            onClick={() => setNonCacheOnly((v) => !v)}
          >
            {t("machines.fleet_live_non_cache_only")}
          </button>
        </div>
      )}

      <div ref={box} className="fl-live-plot">
        {width > 0 && (
          <svg
            width={width}
            height={H + AXIS_H}
            role="img"
            aria-label={t("machines.fleet_live_chart_label", { current: primaryText, avg: avgText })}
            tabIndex={0}
            onKeyDown={onKeyDown}
            onBlur={() => setHoverIdx(null)}
            className="fl-live-svg"
          >
            {axis.ticks.map((v) => (
              <g key={v}>
                <line x1={0} x2={W} y1={y(v)} y2={y(v)} stroke="var(--line)" strokeWidth={1} shapeRendering="crispEdges" />
                <text x={W + 6} y={y(v)} dy="0.35em" className="fl-axis-text tabular-nums">
                  {formatRateAxis(v)}
                </text>
              </g>
            ))}
            {ticks.map((tt) => {
              const tx = x(tt);
              const anchor = tx < 16 ? "start" : tx > W - 16 ? "end" : "middle";
              const hidden = hoverX !== null && Math.abs(tx - hoverX) < 52;
              return (
                <g key={tt}>
                  <line x1={tx} x2={tx} y1={TOP} y2={H} stroke="var(--line)" strokeWidth={1} shapeRendering="crispEdges" />
                  {!hidden && (
                    <text
                      x={anchor === "start" ? 0 : anchor === "end" ? W : tx}
                      y={H + 14}
                      textAnchor={anchor}
                      className="fl-axis-text tabular-nums"
                    >
                      {hm(tt)}
                    </text>
                  )}
                </g>
              );
            })}
            {activeMetric === "tpm" ? (
              <>
                {!nonCacheOnly && (
                  <LiveSeriesLayer
                    values={totalTpmValues}
                    t0={t0}
                    t1={t1}
                    step={step}
                    W={W}
                    top={axis.top}
                    color="var(--accent)"
                    fillOpacity={0.12}
                    strokeWidth={1.8}
                    seriesId="total-tpm"
                  />
                )}
                <LiveSeriesLayer
                  values={nonCacheTpmValues}
                  t0={t0}
                  t1={t1}
                  step={step}
                  W={W}
                  top={axis.top}
                  color="var(--orange)"
                  dashed
                  fillOpacity={nonCacheOnly ? 0.14 : 0.1}
                  strokeWidth={1.6}
                  seriesId="non-cache-tpm"
                />
              </>
            ) : (
              <LiveSeriesLayer values={values} t0={t0} t1={t1} step={step} W={W} top={axis.top} color={accent} seriesId={activeMetric} />
            )}
            {hoverX !== null && idx !== null && hoverT !== null && (
              <g pointerEvents="none" data-live-crosshair>
                <line x1={hoverX} x2={hoverX} y1={TOP} y2={H} stroke="var(--ink-3)" strokeWidth={1} shapeRendering="crispEdges" />
                {activeMetric === "tpm" ? (
                  <>
                    {!nonCacheOnly && (
                      <circle
                        cx={hoverX}
                        cy={y(Math.min(totalTpmValues[idx] ?? 0, axis.top))}
                        r={3.5}
                        fill="var(--accent)"
                        stroke="var(--surface)"
                        strokeWidth={2}
                        data-live-dot="total"
                      />
                    )}
                    <circle
                      cx={hoverX}
                      cy={y(Math.min(nonCacheTpmValues[idx] ?? 0, axis.top))}
                      r={3.5}
                      fill="var(--orange)"
                      stroke="var(--surface)"
                      strokeWidth={2}
                      data-live-dot="non-cache"
                    />
                  </>
                ) : (
                  <circle cx={hoverX} cy={y(Math.min(values[idx], axis.top))} r={3.5} fill={accent} stroke="var(--surface)" strokeWidth={2} />
                )}
                <rect x={Math.min(Math.max(0, hoverX - 28), W - 56)} y={H + 2} width={56} height={16} rx={4} fill="var(--tooltip-bg)" />
                <text x={Math.min(Math.max(28, hoverX), W - 28)} y={H + 14} textAnchor="middle" className="fl-tip-text tabular-nums">
                  {hms(hoverT)}
                </text>
              </g>
            )}
            <rect
              x={0}
              y={0}
              width={W}
              height={H + AXIS_H}
              fill="transparent"
              data-live-overlay
              onPointerMove={onPointer}
              onPointerDown={onPointer}
              onPointerLeave={() => setHoverIdx(null)}
              style={{ touchAction: "pan-y" }}
            />
          </svg>
        )}
        {width === 0 && <div style={{ height: H + AXIS_H }} />}
        {!hasActivity && width > 0 && (
          <p className="fl-live-empty" style={{ paddingRight: AXIS_W }}>
            {t("machines.fleet_live_idle_window")}
          </p>
        )}
      </div>

      {(machineRows.length > 0 || modelRows.length > 0) && (
        <div className="fl-live-splits">
          <div className="fl-split" data-live-split="machines">
            <div className="fl-label">{t("machines.fleet_live_by_computer")}</div>
            {machineRows.length === 0 ? (
              <p className="fl-none">—</p>
            ) : (
              machineRows.map((m) => {
                if (activeMetric === "tpm") {
                  const sup = Boolean(m.total_tokens_supported);
                  const latestTot = m.latest_total_tpm ?? 0;
                  const latestNC = m.latest_non_cache_tpm ?? 0;
                  const totStr = formatTpm(latestTot);
                  const ncStr = formatTpm(latestNC);
                  return (
                    <button
                      key={m.machine}
                      type="button"
                      className="fl-split-row"
                      data-live-machine-row={m.machine}
                      title={
                        sup
                          ? t("machines.fleet_live_tpm_split_title", {
                              total: t("machines-usage.live_tpm_value", { n: totStr }),
                              nonCache: t("machines-usage.live_tpm_value", { n: ncStr }),
                            })
                          : t("machines.fleet_live_tpm_unsupported")
                      }
                      onClick={() => onMachine(m.machine)}
                    >
                      <span className="fl-split-name">
                        <i aria-hidden style={{ background: color.get(m.machine) ?? "var(--ink-3)" }} />
                        <span className="truncate">{m.name || m.machine}</span>
                      </span>
                      <NestedTpmBar totalVal={sup ? latestTot : 0} nonCacheVal={sup ? latestNC : 0} maxTotal={maxMachineVal} />
                      {sup ? (
                        <span className={m.state === "live" ? "fl-split-val fl-split-val-tpm fl-split-live" : "fl-split-val fl-split-val-tpm"}>
                          <span>{totStr}</span>
                          <span aria-hidden className="fl-split-val-sep">/</span>
                          <span className="fl-split-val-noncache">{ncStr}</span>
                        </span>
                      ) : (
                        <span className="fl-split-val">—</span>
                      )}
                    </button>
                  );
                }
                const val = activeMetric === "tps" ? m.latest_tps : m.latest_rpm;
                const barVal = activeMetric === "tps" ? Math.max(m.latest_tps, m.avg_tps) : Math.max(m.latest_rpm, m.avg_rpm);
                const text = activeMetric === "tps"
                  ? t("machines-usage.live_tps_value", { n: formatTps(val) })
                  : t("machines-usage.live_rpm_value", { n: formatRpm(val) });
                return (
                  <button
                    key={m.machine}
                    type="button"
                    className="fl-split-row"
                    data-live-machine-row={m.machine}
                    onClick={() => onMachine(m.machine)}
                  >
                    <span className="fl-split-name">
                      <i aria-hidden style={{ background: color.get(m.machine) ?? "var(--ink-3)" }} />
                      <span className="truncate">{m.name || m.machine}</span>
                    </span>
                    <span className="fl-split-bar">
                      <i style={{ width: `${barVal > 0 ? Math.max(3, Math.round((barVal / maxMachineVal) * 100)) : 0}%`, background: accent }} />
                    </span>
                    <span className={m.state === "live" ? "fl-split-val fl-split-live" : "fl-split-val"}>{text}</span>
                  </button>
                );
              })
            )}
          </div>
          <div className="fl-split" data-live-split="models">
            <div className="fl-label">{t("machines.fleet_live_by_model")}</div>
            {modelRows.length === 0 ? (
              <p className="fl-none">—</p>
            ) : (
              modelRows.map((m) => {
                if (activeMetric === "tpm") {
                  const sup = Boolean(m.total_tokens_supported);
                  const totVal = sup ? (m.total_tpm ?? 0) : 0;
                  const ncVal = sup ? (m.non_cache_tpm ?? 0) : 0;
                  const totStr = formatTpm(totVal);
                  const ncStr = formatTpm(ncVal);
                  return (
                    <div
                      key={m.name}
                      className="fl-split-row fl-split-static"
                      data-live-model-row={m.name}
                      title={
                        sup
                          ? t("machines.fleet_live_tpm_split_title", {
                              total: t("machines-usage.live_tpm_value", { n: totStr }),
                              nonCache: t("machines-usage.live_tpm_value", { n: ncStr }),
                            })
                          : t("machines.fleet_live_tpm_unsupported")
                      }
                    >
                      <span className="fl-split-name fl-split-mono">
                        <span className="truncate">{m.name}</span>
                      </span>
                      <NestedTpmBar totalVal={totVal} nonCacheVal={ncVal} maxTotal={maxModelVal} />
                      {sup ? (
                        <span className="fl-split-val fl-split-val-tpm">
                          <span>{totStr}</span>
                          <span aria-hidden className="fl-split-val-sep">/</span>
                          <span className="fl-split-val-noncache">{ncStr}</span>
                        </span>
                      ) : (
                        <span className="fl-split-val">—</span>
                      )}
                    </div>
                  );
                }
                const val = activeMetric === "tps" ? m.tps : m.rpm;
                const text = activeMetric === "tps"
                  ? t("machines-usage.live_tps_value", { n: formatTps(val) })
                  : t("machines-usage.live_rpm_value", { n: formatRpm(val) });
                return (
                  <div key={m.name} className="fl-split-row fl-split-static" data-live-model-row={m.name}>
                    <span className="fl-split-name fl-split-mono">
                      <span className="truncate">{m.name}</span>
                    </span>
                    <span className="fl-split-bar">
                      <i style={{ width: `${val > 0 ? Math.max(3, Math.round((val / maxModelVal) * 100)) : 0}%`, background: accent }} />
                    </span>
                    <span className="fl-split-val">{text}</span>
                  </div>
                );
              })
            )}
          </div>
        </div>
      )}

      <p className="fl-live-note" data-live-basis-note>
        {t(activeMetric === "tpm" ? "machines-usage.live_tpm_basis_note" : "machines-usage.live_basis_note")}
      </p>
    </section>
  );
}
