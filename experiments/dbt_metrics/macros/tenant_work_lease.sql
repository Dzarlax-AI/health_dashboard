{% macro tenant_work_lease() %}
{% if var('tenant_aggregate_worker',false) %}
    {#- The attempt is read from the environment only while executing, so it never
        enters parse state and a new attempt does not invalidate partial parsing. -#}
    {% set attempt = env_var('HEALTH_DBT_RUN_ATTEMPT') if execute else '00000000-0000-0000-0000-000000000000' %}
    {% if not modules.re.fullmatch('[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}', attempt) %}
        {{ exceptions.raise_compiler_error('HEALTH_DBT_RUN_ATTEMPT must be a lowercase UUID') }}
    {% endif %}
    -- Held until the model transaction commits. A restart issuing a new lease
    -- waits for current writes, then rejects every later model of the orphan.
    do $lease$ begin
        perform 1 from {{ adapter.quote(target.schema) }}.hdbt_work_lease
        where singleton and attempt='{{ attempt }}'::uuid for share;
        if not found then raise exception 'obsolete aggregate work lease'; end if;
    end $lease$
{% endif %}
{% endmacro %}
