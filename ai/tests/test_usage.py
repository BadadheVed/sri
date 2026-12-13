from datetime import datetime, timedelta, timezone

from ai.usage import UsageMeter


class _Clock:
    def __init__(self, now: datetime) -> None:
        self.now = now

    def __call__(self) -> datetime:
        return self.now


def _meter(now=datetime(2026, 6, 1, 12, 0, tzinfo=timezone.utc)):
    clock = _Clock(now)
    return UsageMeter(clock=clock), clock


def test_a_budget_of_zero_is_never_exhausted():
    meter, _ = _meter()
    meter.record(10**9)
    assert not meter.exhausted(0)


def test_it_is_exhausted_once_the_tokens_reach_the_budget():
    meter, _ = _meter()
    assert not meter.exhausted(1000)
    meter.record(600)
    assert not meter.exhausted(1000)
    meter.record(400)
    assert meter.exhausted(1000)
    assert meter.used == 1000


def test_the_count_resets_when_the_utc_day_rolls_over():
    meter, clock = _meter(datetime(2026, 6, 1, 23, 59, tzinfo=timezone.utc))
    meter.record(5000)
    assert meter.exhausted(1000)
    clock.now += timedelta(minutes=2)  # 00:01 the next UTC day
    assert not meter.exhausted(1000) and meter.used == 0
    meter.record(7)
    assert meter.used == 7


def test_the_day_is_the_utc_day_not_the_local_one():
    ist = timezone(timedelta(hours=5, minutes=30))
    meter, clock = _meter(datetime(2026, 6, 1, 23, 0, tzinfo=timezone.utc))
    meter.record(100)
    # 04:30 IST on June 2nd is still 23:00 UTC on June 1st.
    clock.now = datetime(2026, 6, 2, 4, 30, tzinfo=ist)
    assert meter.used == 100
    clock.now = datetime(2026, 6, 2, 5, 30, tzinfo=ist)  # 00:00 UTC on June 2nd
    assert meter.used == 0


def test_the_default_clock_is_utc_now():
    meter = UsageMeter()
    meter.record(3)
    assert meter.used == 3
