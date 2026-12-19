{% macro day_conclusion_kind_v1(last, evening, room_seen) %}
-- The rule order of day_conclusion_v1 for one hour: s is its signals row, p its
-- params, last the conclusion of the hour before, evening the last evening line the
-- day already has (a quiet evening may become calm, never the other way round),
-- room_seen whether the day already had "room": once gone, it does not return after
-- noon. In the morning energy is still filling up until the person wakes.
case
    when s.illness = 'high' then 'pause'
    when s.unwell then 'unwell'
    when s.over and s.part <> 'evening' then 'enough'
    when s.over and (s.short_night or s.sleep_debt) then 'recover_sleep'
    when s.over then 'recover'
    when s.part = 'evening' and (s.short_night or s.sleep_debt) then 'bed'
    when s.short_night or s.score_diff <= -p.easy_gap then 'easy'
    when s.h >= p.day_hour and s.bank <= s.bank_usual - p.low_gap + case when {{ last }} = 'low' then p.low_margin else 0 end then 'low'
    when s.part <> 'evening' and s.sleep_debt then 'catch_up'
    when s.part <> 'evening' and s.room_left and ({{ last }} = 'room' or s.part = 'morning' or not {{ room_seen }}) and s.score_diff >= p.room_gap then 'room'
    when not s.known then 'learning'
    when s.part = 'evening' then case when s.quiet and s.h < p.quiet_until and coalesce({{ evening }}, 'quiet') = 'quiet' then 'quiet' else 'calm' end
    else 'usual'
end
{% endmacro %}
