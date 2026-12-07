import {
  Bar,
  BarChart,
  CartesianGrid,
  Line,
  LineChart,
  ResponsiveContainer,
  Tooltip,
  XAxis,
  YAxis,
} from "recharts";

import { chartTheme } from "./chartTheme";

export interface TrendPoint {
  label: string;
  value: number;
  /** Optional second value of the same day (e.g. the morning level next to the end-of-day value). */
  secondary?: number;
}

export interface TrendChartProps {
  ariaLabel: string;
  data: TrendPoint[];
  tone: "readiness" | "energy";
  color?: string;
  kind?: "line" | "bar";
  unit?: string;
  /** Series names: with both set, bars show `secondary` (pale) next to `value` and a legend names them. */
  valueLabel?: string;
  secondaryLabel?: string;
}

export function TrendChart({
  ariaLabel,
  data,
  tone,
  color,
  kind = "line",
  unit = "",
  valueLabel,
  secondaryLabel,
}: TrendChartProps) {
  if (data.length < 2) {
    return null;
  }

  const stroke = color ?? chartTheme[tone];
  const paired = kind === "bar" && Boolean(valueLabel && secondaryLabel);
  const common = {
    data,
    margin: { top: 8, right: 8, bottom: 0, left: 0 },
  };
  const axes = (
    <>
      <CartesianGrid stroke={chartTheme.grid} vertical={false} />
      <XAxis
        dataKey="label"
        axisLine={false}
        tickLine={false}
        minTickGap={28}
        tick={{ fill: chartTheme.text, fontSize: 11 }}
      />
      <YAxis
        domain={tone === "readiness" ? [0, 100] : kind === "bar"
          ? [(minimum: number) => Math.min(0, minimum), (maximum: number) => Math.max(0, maximum)]
          : ["auto", "auto"]}
        axisLine={false}
        tickLine={false}
        width={42}
        tick={{ fill: chartTheme.text, fontSize: 11 }}
      />
      <Tooltip
        cursor={{ stroke: chartTheme.grid }}
        formatter={(value, name) => [
          `${String(value)}${unit ? ` ${unit}` : ""}`,
          paired ? (name === "secondary" ? secondaryLabel : valueLabel) : ariaLabel,
        ]}
        contentStyle={{
          background: chartTheme.tooltipBackground,
          border: `1px solid ${chartTheme.tooltipBorder}`,
          borderRadius: 12,
          boxShadow: chartTheme.tooltipShadow,
        }}
      />
    </>
  );

  const chart = (
    <div className="trend-chart" role="img" aria-label={ariaLabel}>
      <ResponsiveContainer width="100%" height="100%">
        {kind === "bar" ? (
          <BarChart {...common}>
            {axes}
            {paired ? (
              <Bar
                dataKey="secondary"
                fill={stroke}
                fillOpacity={0.28}
                radius={[5, 5, 1, 1]}
                isAnimationActive={false}
              />
            ) : null}
            <Bar
              dataKey="value"
              fill={stroke}
              radius={[5, 5, 1, 1]}
              isAnimationActive={false}
            />
          </BarChart>
        ) : (
          <LineChart {...common}>
            {axes}
            <Line
              type="monotone"
              dataKey="value"
              stroke={stroke}
              strokeWidth={3}
              dot={false}
              activeDot={{ r: 5 }}
              isAnimationActive={false}
            />
          </LineChart>
        )}
      </ResponsiveContainer>
    </div>
  );
  if (!paired) return chart;
  return (
    <>
      <ul className="trend-chart__legend" style={{ ["--legend-color" as string]: stroke }}>
        <li><span className="trend-chart__swatch trend-chart__swatch--pale" aria-hidden="true" />{secondaryLabel}</li>
        <li><span className="trend-chart__swatch" aria-hidden="true" />{valueLabel}</li>
      </ul>
      {chart}
    </>
  );
}
