-- A positive 00:00:00 sleep point acts as the source's day summary only when
-- keep_sleep_point treats it so: an Apple Health archive row (origin
-- apple_health_xml or an apple-health-import receipt) is an interval fragment
-- even at exactly midnight and never suppresses the night's other fragments.
SELECT h.metric_name, h.hour, h.source
FROM {{ ref('hourly_metrics') }} h
JOIN {{ source('source_data', 'metric_points') }} p
  ON p.metric_name = h.metric_name AND p.source = h.source
 AND SUBSTRING(p.date, 1, 10) = SUBSTRING(h.hour, 1, 10)
WHERE h.metric_name LIKE 'sleep\_%' ESCAPE '\'
  AND SUBSTRING(p.date, 12, 8) = '00:00:00'
  AND p.qty > 0 AND p.quality = 'ok'
  AND p.origin IS DISTINCT FROM 'apple_health_xml'
  AND NOT EXISTS (
      SELECT 1 FROM {{ source('source_data', 'health_records') }} r
      WHERE r.id = p.health_record_id
        AND r.content_type IN ('apple-health-import','apple-health-import; catalog=1')
  )
  AND SUBSTRING(h.hour, 12, 5) <> '00:00'
