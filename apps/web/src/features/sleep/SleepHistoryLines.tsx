import {
  CartesianGrid,
  Line,
  LineChart,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from "recharts";

import { chartTheme } from "../../components/charts/chartTheme";

export type SleepLineKey = "total" | "deep" | "rem" | "core" | "unspecified" | "awake";

export interface SleepLinePoint {
  /** Night (wake date) or, for weekly points, the first night of the week. */
  date: string;
  label: string;
  total: number;
  deep: number;
  rem: number;
  core: number;
  unspecified: number;
  awake: number;
}

export interface SleepHistoryLinesProps {
  ariaLabel: string;
  points: SleepLinePoint[];
  /** Lines to draw, in legend order, with their reader-facing names. */
  series: { key: SleepLineKey; name: string }[];
  hoursUnit: string;
  /** Called with a night's date when a daily point is clicked. */
  onSelect?: (date: string) => void;
}

const stroke: Record<SleepLineKey, string> = {
  total: "var(--today-sleep)",
  deep: "var(--sleep-phase-deep)",
  rem: "var(--sleep-phase-rem)",
  core: "var(--sleep-phase-core)",
  unspecified: "var(--sleep-phase-unspecified)",
  awake: "var(--sleep-phase-awake)",
};

export function SleepHistoryLines({ ariaLabel, points, series, hoursUnit, onSelect }: SleepHistoryLinesProps) {
  const locale = document.documentElement.lang || undefined;
  const number = new Intl.NumberFormat(locale, { maximumFractionDigits: 1 });
  return (
    <div className="sleep-history-lines" role="img" aria-label={ariaLabel}>
      <ResponsiveContainer width="100%" height="100%">
        <LineChart
          data={points}
          margin={{ top: 8, right: 8, bottom: 0, left: 3 }}
          onClick={(state) => {
            const index = typeof state?.activeTooltipIndex === "number" ? state.activeTooltipIndex : Number(state?.activeTooltipIndex);
            const point = Number.isInteger(index) ? points[index] : undefined;
            if (point && onSelect) onSelect(point.date);
          }}
        >
          <CartesianGrid stroke={chartTheme.grid} vertical={false} />
          <XAxis
            dataKey="label"
            axisLine={false}
            tickLine={false}
            minTickGap={36}
            tick={{ fill: chartTheme.text, fontSize: 11 }}
          />
          <YAxis
            domain={[0, (maximum: number) => Math.max(10, Math.ceil(maximum))]}
            allowDecimals={false}
            axisLine={false}
            tickLine={false}
            width="auto"
            tick={{ fill: chartTheme.text, fontSize: 11 }}
          />
          <Tooltip
            cursor={{ stroke: chartTheme.grid }}
            formatter={(value, name) => [
              `${typeof value === "number" ? number.format(value) : String(value)} ${hoursUnit}`,
              name,
            ]}
            contentStyle={{
              background: chartTheme.tooltipBackground,
              border: `1px solid ${chartTheme.tooltipBorder}`,
              borderRadius: 12,
              boxShadow: chartTheme.tooltipShadow,
            }}
          />
          {/* The page draws the legend; total last so it stays on top of the phases. */}
          {[...series].sort((a, b) => Number(a.key === "total") - Number(b.key === "total")).map(({ key, name }) => (
            <Line
              key={key}
              type="monotone"
              dataKey={key}
              name={name}
              stroke={stroke[key]}
              strokeWidth={key === "total" ? 3 : 1.75}
              dot={false}
              activeDot={{ r: key === "total" ? 5 : 3.5 }}
              isAnimationActive={false}
            />
          ))}
        </LineChart>
      </ResponsiveContainer>
    </div>
  );
}
