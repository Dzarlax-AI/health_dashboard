{% macro day_conclusion_kind_v1(last, evening) %}
-- The rule order of day_conclusion_v1 for one hour: s is its signals row, p its
-- params, last the conclusion of the hour before, evening the evening line the
-- day already has (an evening keeps one).
case
    when s.illness = 'high' then 'pause'
    when s.over then case when s.part = 'evening' then 'recover' else 'enough' end
    when s.part = 'evening' and (s.short_night or s.sleep_debt) then 'bed'
    when s.short_night or s.score_diff <= -p.easy_gap + case when {{ last }} = 'easy' then p.easy_margin else 0 end then 'easy'
    when s.h >= p.day_hour and s.bank <= s.bank_usual - p.low_gap + case when {{ last }} = 'low' then p.low_margin else 0 end then 'low'
    when s.part <> 'evening' and s.room_left
         and s.score_diff >= p.room_gap - case when {{ last }} = 'room' then p.room_margin else 0 end then 'room'
    when s.part = 'evening' then coalesce({{ evening }}, case when s.quiet then 'quiet' else 'calm' end)
    when s.sleep_debt then 'catch_up'
    else 'usual'
end
{% endmacro %}
