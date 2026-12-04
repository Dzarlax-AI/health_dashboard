{% macro keep_sleep_point(relation, outer_row, receipts) %}
NOT (
		NOT (
			SUBSTRING({{ outer_row }}.date, 12, 8) = '00:00:00'
			AND {{ outer_row }}.origin IS DISTINCT FROM 'apple_health_xml'
			AND NOT EXISTS (
				SELECT 1 FROM {{ receipts }} r
				WHERE r.id = {{ outer_row }}.health_record_id
				  AND r.content_type IN ('apple-health-import','apple-health-import; catalog=1')
			)
		)
		AND EXISTS (
			SELECT 1 FROM {{ relation }} p2
			WHERE p2.metric_name = {{ outer_row }}.metric_name
			  AND SUBSTRING(p2.date, 1, 10) = SUBSTRING({{ outer_row }}.date, 1, 10)
			  AND p2.source = {{ outer_row }}.source
			  AND SUBSTRING(p2.date, 12, 8) = '00:00:00'
			  AND p2.qty > 0
			  AND p2.quality = 'ok'
			  AND p2.origin IS DISTINCT FROM 'apple_health_xml'
			  AND NOT EXISTS (
				SELECT 1 FROM {{ receipts }} r2
				WHERE r2.id = p2.health_record_id
				  AND r2.content_type IN ('apple-health-import','apple-health-import; catalog=1')
			  )
		)
	)
{% endmacro %}
