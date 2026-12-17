"""Escalation of stale agents (Brian, 2026-12-17): the CoS stale, half the agents stale, or a stale alert the CoS left
unanswered for an hour goes to Brian's Claude; an escalation Brian's Claude left unanswered for an hour goes to Brian.

Run: python3 -m unittest discover -s .buzz/images/promise-watcher-rh/tests
"""
import os
import sys
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from test_freshness import HOMES, ev, world  # noqa: E402
from test_watcher import NOW, ORG, PK  # noqa: E402
import watcher as w  # noqa: E402

H = 3600
STAFF = w.ESC_CHANNEL
CONF = {"gap": 6 * H, "gaps": {}, "drill": None}


def ages(**kw):
    """Every watched agent fresh (10 min) unless given (cos_rh= for cos-rh)."""
    out = {"cos-rh": 600, "grocery": 600, "todo": 600}
    out.update({k.replace("_", "-"): v for k, v in kw.items()})
    return out


def alert(role, at):
    """An open stale: thread for liveness-<role>, as stale_threads gives it."""
    root = ev("watcher", f"stale: liveness-{role} unreadable for 25 min (HTTP 503), max 20 min", STAFF, at=at)
    return {"post": root, "channel": STAFF, "events": [root]}


def incident(roles, at, replies=()):
    root = ev("watcher", f"escalation: stale {roles} (the CoS is stale)\nBrian's Claude: ...", STAFF, at=at)
    return {"post": root, "events": [root] + [ev(r, t, STAFF, reply_to=root["id"], at=a) for r, t, a in replies]}


def plan(a, threads=None, inc=None, conf=CONF):
    return w.escalation_plan(world(), a, conf, threads or {}, inc, PK["watcher"])


class Triggers(unittest.TestCase):
    def test_all_fresh_posts_nothing(self):
        self.assertEqual(plan(ages()), [])

    def test_one_agent_past_its_gap_alone_posts_nothing(self):
        # 1 of 3 is under half, the CoS is fresh and there is no unanswered alert: the stale: post to the CoS is enough.
        self.assertEqual(plan(ages(grocery=7 * H)), [])

    def test_the_cos_stale_escalates_to_brians_claude(self):
        [(ch, reply, pk, text)] = plan(ages(cos_rh=7 * H))
        self.assertEqual((ch, reply, pk), (STAFF, None, PK["brians-claude"]))
        self.assertTrue(text.startswith("escalation: stale cos-rh (the CoS is stale)\nBrian's Claude: "), text)
        self.assertIn("cos-rh 7 h ago (max 6 h)", text)

    def test_half_the_agents_stale_escalates(self):
        [(_, _, pk, text)] = plan(ages(grocery=7 * H, todo=8 * H))
        self.assertEqual(pk, PK["brians-claude"])
        self.assertTrue(text.startswith("escalation: stale grocery, todo (2 of 3 agents stale)"), text)

    def test_under_the_gap_is_not_stale(self):
        self.assertEqual(plan(ages(cos_rh=6 * H, grocery=6 * H, todo=6 * H)), [])

    def test_a_per_agent_gap(self):
        conf = dict(CONF, gaps={"cos-rh": 12 * H})
        self.assertEqual(plan(ages(cos_rh=7 * H), conf=conf), [])
        self.assertEqual(len(plan(ages(cos_rh=13 * H), conf=conf)), 1)

    def test_an_unknown_check_in_is_not_stale(self):
        self.assertEqual(plan(ages(cos_rh=None, grocery=None)), [])

    def test_an_alert_the_cos_left_unanswered_for_an_hour_escalates(self):
        threads = {"liveness-grocery": alert("grocery", NOW - H - 60)}
        [(_, reply, pk, text)] = plan(ages(grocery=7 * H), threads)
        self.assertEqual((reply, pk), (None, PK["brians-claude"]))
        self.assertTrue(text.startswith("escalation: stale grocery (no word from the CoS on the stale alert for "
                                        "grocery in 60 min)"), text)

    def test_an_alert_the_cos_answered_does_not(self):
        t = alert("grocery", NOW - 2 * H)
        t["events"].append(ev("cos-rh", "Looking: its sandbox is rebuilding.", STAFF, reply_to=t["post"]["id"], at=NOW - H))
        self.assertEqual(plan(ages(grocery=7 * H), {"liveness-grocery": t}), [])

    def test_an_alert_under_an_hour_old_does_not(self):
        self.assertEqual(plan(ages(grocery=7 * H), {"liveness-grocery": alert("grocery", NOW - 30 * 60)}), [])

    def test_an_unanswered_alert_for_an_agent_under_its_gap_does_not(self):
        self.assertEqual(plan(ages(grocery=2 * H), {"liveness-grocery": alert("grocery", NOW - H - 60)}), [])

    def test_the_watchers_own_escalated_step_is_no_cos_answer(self):
        t = alert("grocery", NOW - 5 * H)
        t["events"].append(ev("watcher", "escalated: stale liveness-grocery to Brian's Claude", STAFF,
                              reply_to=t["post"]["id"], at=NOW - H))
        self.assertEqual(len(plan(ages(grocery=7 * H), {"liveness-grocery": t})), 1)


class Incident(unittest.TestCase):
    def test_one_post_per_incident(self):
        # Open and still stale, within the hour: nothing, even with more agents stale now.
        inc = incident("cos-rh", NOW - 20 * 60)
        self.assertEqual(plan(ages(cos_rh=7 * H, grocery=7 * H, todo=7 * H), inc=inc), [])

    def test_brians_claude_silent_an_hour_goes_to_brian(self):
        [(ch, reply, pk, text)] = plan(ages(cos_rh=7 * H), inc=incident("cos-rh", NOW - H - 60))
        self.assertEqual((ch, pk), (STAFF, PK["brian"]))
        self.assertIsNotNone(reply)
        self.assertTrue(text.startswith("escalation: to Brian, no word from Brian's Claude here for 61 min\nBrian: "), text)
        self.assertIn("cos-rh 7 h ago (max 6 h)", text)

    def test_a_post_from_brians_claude_holds_the_step(self):
        inc = incident("cos-rh", NOW - 3 * H, [("brians-claude", "On it: cos-0 is crash looping, looking.", NOW - 2 * H)])
        self.assertEqual(plan(ages(cos_rh=7 * H), inc=inc), [])
        # A restart notice is no answer.
        inc = incident("cos-rh", NOW - 3 * H, [("brians-claude", "Back.", NOW - 2 * H)])
        [(_, _, pk, _)] = plan(ages(cos_rh=7 * H), inc=inc)
        self.assertEqual(pk, PK["brian"])

    def test_the_step_to_brian_is_posted_once(self):
        inc = incident("cos-rh", NOW - 3 * H, [("watcher", "escalation: to Brian, no word from Brian's Claude here for 61 min",
                                             NOW - 2 * H)])
        self.assertEqual(plan(ages(cos_rh=7 * H), inc=inc), [])

    def test_a_forged_step_does_not_count(self):
        inc = incident("cos-rh", NOW - 3 * H, [("stranger", "escalation: to Brian, no word", NOW - 2 * H)])
        self.assertEqual(len(plan(ages(cos_rh=7 * H), inc=inc)), 1)

    def test_resolved_once_every_agent_named_is_fresh(self):
        inc = incident("cos-rh, grocery", NOW - 3 * H)
        self.assertEqual(len(plan(ages(cos_rh=600, grocery=7 * H), inc=inc)), 1)  # grocery still stale: the step to Brian
        [(ch, reply, pk, text)] = plan(ages(cos_rh=600, grocery=900), inc=inc)
        self.assertEqual((ch, reply, pk), (STAFF, inc["post"]["id"], None))
        self.assertTrue(text.startswith("resolved: stale cos-rh, grocery checked in again"), text)

    def test_an_unknown_check_in_keeps_it_open(self):
        inc = incident("cos-rh", NOW - 20 * 60)
        self.assertEqual(plan(ages(cos_rh=None), inc=inc), [])

    def test_an_agent_no_longer_watched_counts_as_resolved(self):
        a = ages()
        del a["todo"]
        [(_, _, _, text)] = plan(a, inc=incident("todo", NOW - 20 * 60))
        self.assertTrue(text.startswith("resolved: stale todo"), text)

    def test_the_newest_open_escalation_is_the_incident(self):
        old = ev("watcher", "escalation: stale cos-rh (the CoS is stale)", STAFF, at=NOW - 5 * H)
        new = ev("watcher", "escalation: stale grocery, todo (2 of 3 agents stale)", STAFF, at=NOW - H)
        done = ev("watcher", "resolved: stale grocery, todo checked in again", STAFF, reply_to=new["id"], at=NOW - 60)
        threads = {old["id"]: [old], new["id"]: [new]}
        got = w.escalation_incident([old, new], lambda ch, r: threads[r], PK["watcher"])
        self.assertEqual(got["post"]["id"], new["id"])
        threads[new["id"]].append(done)
        self.assertIsNone(w.escalation_incident([old, new], lambda ch, r: threads[r], PK["watcher"]))

    def test_other_keys_and_forged_posts_are_not_state(self):
        other = ev("cos-rh", "escalation: stale cos-rh (the CoS is stale)", STAFF)
        forged = dict(ev("watcher", "escalation: stale cos-rh (the CoS is stale)", STAFF), content="escalation: stale x (y)")
        self.assertIsNone(w.escalation_incident([other, forged], lambda ch, r: [], PK["watcher"]))


class Config(unittest.TestCase):
    ROLES = ["cos-rh", "grocery", "todo"]

    def test_defaults_without_a_block(self):
        self.assertEqual(w.load_escalation({}, ORG, self.ROLES), ({"gap": 6 * H, "gaps": {}, "drill": None}, []))

    def test_block(self):
        conf, problems = w.load_escalation({"escalation": {"max_gap": "4h", "gaps": {"grocery": "12h"},
                                                           "drill": {"role": "escalation-drill", "max_gap": "1m"}}},
                                           ORG, self.ROLES)
        self.assertEqual((conf, problems), ({"gap": 4 * H, "gaps": {"grocery": 12 * H},
                                             "drill": ("escalation-drill", 60)}, []))

    def test_bad_values_are_reported_and_left_at_the_default(self):
        conf, problems = w.load_escalation({"escalation": {"max_gap": "5m", "gaps": {"nobody": "1h", "todo": "x"},
                                                           "drill": {"role": "grocery", "max_gap": "1m"}}},
                                           ORG, self.ROLES)
        self.assertEqual((conf, len(problems)), ({"gap": 6 * H, "gaps": {}, "drill": None}, 4))


class Drill(unittest.TestCase):
    CONF = dict(CONF, drill=("escalation-drill", 60))

    def test_a_stale_drill_escalates_and_never_counts_as_an_agent(self):
        [(_, _, pk, text)] = plan(ages(**{"escalation-drill": 120}), conf=self.CONF)
        self.assertEqual(pk, PK["brians-claude"])
        self.assertTrue(text.startswith("escalation: stale escalation-drill (a drill)"), text)
        # Two agents and the drill stale: still 1 of 3 agents, not half.
        self.assertTrue(plan(ages(grocery=7 * H, **{"escalation-drill": 120}), conf=self.CONF)[0][3].startswith(
            "escalation: stale escalation-drill, grocery (a drill)"))

    def test_removing_the_drill_resolves_it(self):
        [(_, _, _, text)] = plan(ages(), inc=incident("escalation-drill", NOW - 10 * 60), conf=CONF)
        self.assertTrue(text.startswith("resolved: stale escalation-drill"), text)


class CheckIns(unittest.TestCase):
    def setUp(self):
        w._UNREAD.clear()

    def test_an_unreadable_check_in_counts_from_its_open_alert(self):
        o = {"id": "liveness-grocery", "max_age": 20 * 60, "source": ("liveness", "grocery")}
        w._UNREAD["liveness-grocery"] = (NOW - 30 * 60, "HTTP 503")  # this process: 30 min since a restart
        st = (True, None, "unreadable for 30 min")
        self.assertEqual(w.checkin_age(o, st, None, NOW), 30 * 60)
        self.assertEqual(w.checkin_age(o, st, alert("grocery", NOW - 7 * H), NOW), 7 * H + 20 * 60)
        self.assertIsNone(w.checkin_age(o, (None, 5 * H, "mid follow"), None, NOW))
        self.assertEqual(w.checkin_age(o, (False, 300, "last moved 5 min ago"), None, NOW), 300)

    def test_step_reads_the_check_ins_and_escalates(self):
        outs = [{"id": f"liveness-{r}", "owner": "cos-rh", "max_age": 3 * H, "about": r, "source": ("liveness", r)}
                for r in ("cos-rh", "grocery", "todo")]
        wld = world()
        wld.escalation = dict(CONF)
        reads = {("liveness", "grocery"): (NOW - 600, None), ("liveness", "todo"): (NOW - 600, None),
                 ("liveness", "cos-rh"): (NOW - 7 * H, None)}
        states = w.output_states(outs, NOW, read=lambda src: reads[src])
        posts = w.escalation_step(wld, outs, states, {}, lambda ch: [], lambda ch, r: [], PK["watcher"], NOW)
        [(ch, reply, pk, text)] = posts
        self.assertEqual((ch, reply, pk), (STAFF, None, PK["brians-claude"]))
        self.assertTrue(text.startswith("escalation: stale cos-rh (the CoS is stale)"), text)

    def test_the_drill_is_the_only_extra_check_in(self):
        self.assertEqual(w.checkin_outputs(world(), CONF), [])
        [o] = w.checkin_outputs(world(), dict(CONF, drill=("escalation-drill", 60)))
        self.assertEqual((o["id"], o["max_age"], o["source"]), ("checkin-escalation-drill", 60, ("liveness", "escalation-drill")))


if __name__ == "__main__":
    unittest.main()
