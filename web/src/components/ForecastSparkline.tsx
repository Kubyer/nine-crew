import { ForecastState } from '../types'

interface ForecastSparklineProps {
  forecast: ForecastState
}

export function ForecastSparkline({ forecast }: ForecastSparklineProps) {
  const observed = forecast.series
  const predicted = forecast.predicted
  const upper95 = forecast.upper_95

  const totalPoints = observed.length + predicted.length
  if (totalPoints === 0) {
    return (
      <div className="command-box" role="status">
        No burn-rate samples recorded yet.
      </div>
    )
  }

  const width = 560
  const height = 140
  const padX = 16
  const padY = 16
  const plotW = width - padX * 2
  const plotH = height - padY * 2

  const allValues = [...observed, ...predicted, ...upper95]
  const minVal = Math.min(...allValues, 0)
  const maxVal = Math.max(...allValues, 1)
  const range = Math.max(maxVal - minVal, 1)

  const denom = Math.max(totalPoints - 1, 1)
  const xAt = (index: number) => padX + (index / denom) * plotW
  const yAt = (val: number) => padY + plotH - ((val - minVal) / range) * plotH

  const observedPoints = observed.map((v, i) => `${xAt(i).toFixed(1)},${yAt(v).toFixed(1)}`).join(' ')

  const predStartIndex = observed.length > 0 ? observed.length - 1 : 0
  const predSeed = observed.length > 0 ? [observed[observed.length - 1], ...predicted] : predicted
  const predictedPoints = predSeed
    .map((v, i) => `${xAt(predStartIndex + i).toFixed(1)},${yAt(v).toFixed(1)}`)
    .join(' ')

  const upperSeed = observed.length > 0 ? [observed[observed.length - 1], ...upper95] : upper95
  const upperPoints = upperSeed
    .map((v, i) => `${xAt(predStartIndex + i).toFixed(1)},${yAt(v).toFixed(1)}`)
    .join(' ')

  return (
    <div>
      <svg
        viewBox={`0 0 ${width} ${height}`}
        width="100%"
        height="140"
        role="img"
        aria-label="Monochrome token burn forecast chart"
        style={{ display: 'block', border: '1px solid #E5E5E5', backgroundColor: '#FFFFFF' }}
      >
        <line
          x1={padX}
          y1={padY + plotH}
          x2={width - padX}
          y2={padY + plotH}
          stroke="#E5E5E5"
          strokeWidth="1"
        />
        <line
          x1={padX}
          y1={padY}
          x2={width - padX}
          y2={padY}
          stroke="#E5E5E5"
          strokeWidth="1"
          strokeDasharray="2 3"
        />
        {upper95.length > 0 && (
          <polyline
            fill="none"
            stroke="#A3A3A3"
            strokeWidth="1"
            strokeDasharray="2 2"
            points={upperPoints}
          />
        )}
        {predicted.length > 0 && (
          <polyline
            fill="none"
            stroke="#525252"
            strokeWidth="1.5"
            strokeDasharray="4 3"
            points={predictedPoints}
          />
        )}
        {observed.length > 0 && (
          <polyline
            fill="none"
            stroke="#0A0A0A"
            strokeWidth="2"
            points={observedPoints}
          />
        )}
        {observed.map((v, i) => (
          <circle key={`obs-${i}`} cx={xAt(i)} cy={yAt(v)} r="2.5" fill="#0A0A0A" />
        ))}
      </svg>
      <div
        className="mono-meta"
        style={{ display: 'flex', justifyContent: 'space-between', marginTop: '6px' }}
      >
        <span>Solid: observed · Dashed: predicted · Dotted: upper 95%</span>
        <span>Peak: {Math.round(maxVal)} tok</span>
      </div>
    </div>
  )
}
