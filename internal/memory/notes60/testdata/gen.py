#!/usr/bin/env python3
"""Writes the made-up notes of 60 days and 60 questions on them, for one world.

    python3 gen.py open   > open.json
    python3 gen.py sealed > sealed/sealed.json

The sealed half has been run more than once, so it no longer counts as unseen.

Each world is its own pair of invented companies with their own names and
values, drawn from the same kinds of event. Every note carries what a reader
model, prompted with the numbered sentences of the note, may answer: the facts
with the sentences they come from, and the sentences it drops and why. The
reader is not perfect on purpose: it words the same question differently from
one note to the next, names the same thing in other ways, says less in a fact
line than the note did, and drops status news and things said in confidence.
Each sentence that carries a value is labelled with its slot (one question)
and value, so that a fake decider can answer as a careful model would when it
is shown the right candidate.

All names, places, companies and values are invented.
"""
import json
import random
import sys
from datetime import datetime, timedelta, timezone

WORLDS = {
    "open": dict(
        seed=11,
        a=("quarry", "Quarry Lane Ceramics"),
        b=("fern", "Fernhollow Bikes"),
        a_people=["Ilse Varga", "Tomas Brenn", "Odile Marsh", "Pavel Okon", "Rhea Lind", "Joss Kettle"],
        b_people=["Mina Duarte", "Sefa Holm", "Brook Yarrow", "Lenz Coto"],
        outsiders=["Gus Pellam", "Wren Ostrow"],
        suppliers=["Fennick Clays", "Ostrow Glazes"],
        projects=["Kestrel", "Larkspur", "Quillon", "Tarn"],
        systems=["ledger-02", "kiln-monitor", "shopfront"],
        customers=["Hollis Interiors", "Marrow & Daughters", "Pinecastle Hotels"],
        products=["the Dune mug", "the Cobble planter"],
        features=["a dishwasher-safe glaze", "a drainage tray"],
        desks=["returns desk", "trade counter"],
        b_proj="Spoke",
    ),
    "sealed": dict(
        seed=29,
        a=("harrow", "Harrowgate Looms"),
        b=("cinder", "Cinderford Kayaks"),
        a_people=["Agnes Pruitt", "Marek Sohl", "Della Quint", "Ravi Tamm", "Ottilie Fenn", "Hugo Brask"],
        b_people=["Nell Arvo", "Kasimir Dyce", "Zora Pelt", "Emrys Gale"],
        outsiders=["Cato Willet", "Ines Marlow"],
        suppliers=["Brackwater Wool", "Selden Dyeworks"],
        projects=["Osprey", "Bramble", "Cindertrack", "Wick"],
        systems=["mill-db", "loom-scheduler", "webstore"],
        customers=["Tollan Outfitters", "Fairweather Rooms", "Grislow Theatre"],
        products=["the Moor throw", "the Heath cushion"],
        features=["a machine-washable weave", "a zip-off cover"],
        desks=["sample library", "dispatch bench"],
        b_proj="Paddle",
    ),
}

START = datetime(2026, 3, 2, tzinfo=timezone.utc)
DAYS = 60
MONTHS = ["January", "February", "March", "April", "May", "June", "July", "August", "September", "October"]


def handle(name):
    return name.split()[0].lower()


class World:
    def __init__(self, cfg):
        self.cfg = cfg
        self.r = random.Random(cfg["seed"])
        self.notes = []
        self.questions = []
        self.n = 0
        a, b = cfg["a"], cfg["b"]
        self.people = []
        for p in cfg["a_people"]:
            self.people.append(dict(handle=handle(p), name=p, company=a[0]))
        for p in cfg["b_people"]:
            self.people.append(dict(handle=handle(p), name=p, company=b[0]))
        self.people.append(dict(handle="op", name="Nadia Ferro", company=""))
        A = [handle(p) for p in cfg["a_people"]]
        B = [handle(p) for p in cfg["b_people"]]
        self.A, self.B = A, B
        self.chats = {
            "a-team": dict(members=["op"] + A, open_to=a[0], boundary=a[0], name=a[1] + " team"),
            "a-leads": dict(members=["op"] + A[:3], open_to="", boundary=a[0], name=a[1] + " leads"),
            "b-team": dict(members=["op"] + B, open_to=b[0], boundary=b[0], name=b[1] + " team"),
            "op": dict(members=["op"], open_to="", boundary="", name="the operator's own notes"),
            "suppliers": dict(members=["op", A[0]] + [handle(o) for o in cfg["outsiders"]], open_to="", boundary=a[0], name="supplier chat"),
        }
        for h in A + B:
            self.chats["dm-" + h] = dict(members=["op", h], open_to="", boundary=a[0] if h in A else b[0], name="direct chat with " + h, direct=True)
        self.taken = set()

    def at(self, day, hour=None):
        hour = self.r.randint(8, 17) if hour is None else hour
        return START + timedelta(days=day, hours=hour, minutes=self.r.randint(0, 59))

    def note(self, day, chat, by, sentences, read, hour=None):
        """sentences: list of (text, slot or None, value or None)."""
        self.n += 1
        text = " ".join(s[0] for s in sentences)
        self.notes.append(dict(
            id="n%03d" % self.n, at=self.at(day, hour).isoformat(), chat=chat, by=by, text=text,
            sentences=[dict(text=s[0], slot=s[1] or "", value=s[2] or "") for s in sentences],
            read=read))

    def ask(self, day, chat, by, text, kind, must=(), old=(), never=(), hour=18):
        self.questions.append(dict(
            id="q%03d" % (len(self.questions) + 1), kind=kind, at=self.at(day, hour).isoformat(), chat=chat, by=by,
            text=text, must=list(must), old=list(old), never=list(never)))

    def pick(self, xs):
        return self.r.choice(xs)

    def name(self, h):
        return next(p["name"] for p in self.people if p["handle"] == h)


def fact(text, about, matter, value, frm, kind="stated", keep="months", asked=(), until=""):
    return dict(fact=text, about=about, matter=matter, value=value, kind=kind, keep=keep, until=until, asked=list(asked), **{"from": frm})


def reading(note="facts", facts=(), dropped=(), why="", keep=""):
    return dict(note=note, why=why, keep=keep, facts=list(facts), dropped=[dict(n=n, why=w) for n, w in dropped])


SMALL = ["Thanks all.", "Will look again tomorrow.", "Good work, everyone.", "More on Friday.", "Coffee is in the kitchen."]


def date(d):
    return (START + timedelta(days=d)).strftime("%Y-%m-%d")


def changes(w, cfg):
    """16 questions: a value that changes, worded otherwise the second time."""
    r = w.r
    P, A = cfg["projects"], w.A
    kinds = []
    for i, p in enumerate(P):
        d1, d2 = 2 + r.randint(0, 12), 26 + r.randint(0, 14)
        a, b = 40 + i * 3, 40 + i * 3 + r.choice([1, 2, 4])
        kinds.append(("budget", p, "EUR %d,000" % a, "EUR %d,500" % b,
                      "The {p} budget is {v}.", "Budget for {p} goes up to {v} after the review.",
                      ["budget", "project budget", "spending cap"], ["{p}", "Project {p}", "the {p} project"],
                      "How much money do we have for {p}?", d1, d2))
    for i, p in enumerate(P[:3]):
        d1, d2 = 3 + r.randint(0, 10), 30 + r.randint(0, 12)
        v1, v2 = date(40 + i * 5), date(45 + i * 5 + r.randint(1, 4))
        kinds.append(("launch", p, v1, v2,
                      "{p} launches on {v}.", "We moved the {p} go-live to {v}.",
                      ["launch date", "go-live", "release date"], ["{p}", "{p} launch", "Project {p}"],
                      "When does {p} go live?", d1, d2))
    for i, s in enumerate(cfg["systems"]):
        d1, d2 = 4 + r.randint(0, 10), 28 + r.randint(0, 15)
        v1, v2 = "4.%d.1" % (i + 1), "4.%d.0" % (i + 2)
        kinds.append(("version", s, v1, v2,
                      "{p} runs version {v}.", "Upgraded {p} to {v} last night.",
                      ["version", "software version", "release"], ["{p}", "the {p} server", "{p} host"],
                      "What version is {p} on?", d1, d2))
    for i, c in enumerate(cfg["customers"]):
        d1, d2 = 5 + r.randint(0, 10), 27 + r.randint(0, 15)
        carriers = ["Swiftline", "Corvid Freight", "Haldane Haulage", "Bluegate Couriers", "Ember Logistics", "Pell Transport"]
        v1, v2 = carriers[2 * i], carriers[2 * i + 1]
        kinds.append(("carrier", c, v1, v2,
                      "Orders for {p} go out with {v}.", "From now on {p} shipments are handled by {v} instead.",
                      ["carrier", "shipping carrier", "courier"], ["{p}", "customer {p}", "{p} account"],
                      "Which courier do we use for {p}?", d1, d2))
    leads = ["standup", "design review", "stock count"]
    for i, m in enumerate(leads[:3]):
        d1, d2 = 2 + r.randint(0, 8), 25 + r.randint(0, 15)
        v1, v2 = ["Tuesday 09:30", "Thursday 14:00", "Friday 16:00"][i], ["Wednesday 10:15", "Monday 11:00", "Friday 08:45"][i]
        kinds.append(("meeting", "weekly " + m, v1, v2,
                      "The {p} is on {v}.", "Heads up: {p} now happens {v}.",
                      ["meeting time", "time", "schedule"], ["{p}", "the {p} meeting", "{p} slot"],
                      "When is the {p}?", d1, d2))
    r.shuffle(kinds)
    for k in kinds[:16]:
        kind, p, v1, v2, f1, f2, matters, abouts, q, d1, d2 = k
        slot = "change:%s:%s" % (kind, p)
        chat = "a-team"
        s1 = f1.format(p=p, v=v1)
        by1, by2 = w.pick(A), w.pick(A)
        # the first: alone, or inside a longer note
        if r.random() < 0.5:
            w.note(d1, chat, by1, [(s1, slot, v1)],
                   reading(facts=[fact(s1, abouts[0].format(p=p), matters[0], v1, [1], asked=[q.format(p=p)])]))
        else:
            extra = w.pick(SMALL)
            w.note(d1, chat, by1, [("Notes from today's call.", None, None), (s1, slot, v1), (extra, None, None)],
                   reading(facts=[fact(s1, abouts[0].format(p=p), matters[0], v1, [2], asked=[q.format(p=p)])],
                           dropped=[(1, "small talk"), (3, "small talk")]))
        # sometimes said again before it changes
        if r.random() < 0.4:
            dm = d1 + r.randint(2, 8)
            s = "As a reminder, " + f1.format(p=p, v=v1)[0].lower() + f1.format(p=p, v=v1)[1:]
            w.note(dm, chat, w.pick(A), [(s, slot, v1)],
                   reading(facts=[fact(s, w.pick(abouts).format(p=p), w.pick(matters), v1, [1], kind="recalled")]))
        # the change, worded otherwise by the reader as well
        s2 = f2.format(p=p, v=v2)
        about2, matter2 = w.pick(abouts[1:]).format(p=p), w.pick(matters[1:])
        if r.random() < 0.5:
            w.note(d2, chat, by2, [(s2, slot, v2)],
                   reading(facts=[fact(s2, about2, matter2, v2, [1], kind=w.pick(["changed", "stated"]))]))
        else:
            w.note(d2, chat, by2, [("Quick round-up.", None, None), ("Two things for everyone.", None, None), (s2, slot, v2),
                                    ("The rest stays as planned.", None, None)],
                   reading(facts=[fact(s2, about2, matter2, v2, [3], kind="changed")],
                           dropped=[(1, "small talk"), (2, "small talk"), (4, "nothing new")]))
        w.ask(min(d2 + r.randint(1, 10), DAYS - 1), "a-team", w.pick(A), q.format(p=p), "change", must=[v2], old=[v1])


def repeats(w, cfg):
    """6 questions: one fact said three or four times in other words."""
    r = w.r
    A = w.A
    items = [
        ("wifi", "the guest wifi", "network name", "QLguest-5G", ["The guest wifi network is {v}.", "Visitors use {v} for wifi.", "Wifi for guests: {v}.", "Guests connect to {v}."],
         "What is the guest network called?"),
        ("parking", "visitor parking", "location", "the yard behind unit 7", ["Visitors park in {v}.", "Visitor parking is {v}.", "Tell visitors to park in {v}.", "Parking for guests is {v}."],
         "Where should visitors park?"),
        ("bins", "recycling collection", "day", "every other Thursday", ["Recycling is collected {v}.", "The recycling truck comes {v}.", "Recycling pickup: {v}.", "Recycling goes out {v}."],
         "When is recycling picked up?"),
        ("printer", "the office printer", "location", "the corridor by the stairs", ["The printer is in {v}.", "Printer moved for good to {v}.", "You'll find the printer in {v}.", "Printer: {v}."],
         "Where is the printer?"),
        ("vat", "invoices", "VAT number", "QL-448-2913", ["Our VAT number is {v}.", "Put VAT number {v} on invoices.", "VAT no. {v}.", "Invoices carry {v} as the VAT number."],
         "Which VAT number goes on invoices?"),
        ("lunch", "Friday team lunch", "place", "Ottoline's Kitchen", ["Friday lunch is at {v}.", "Team lunch on Fridays: {v}.", "We eat at {v} on Fridays.", "Friday lunch, {v} as usual."],
         "Where is the Friday lunch?"),
    ]
    for key, about, matter, v, frames, q in items:
        slot = "repeat:" + key
        days = sorted(r.sample(range(1, 50), r.randint(3, 4)))
        for i, d in enumerate(days):
            s = frames[i].format(v=v)
            w.note(d, "a-team", w.pick(A), [(s, slot, v)],
                   reading(facts=[fact(s, about if r.random() < 0.6 else about.replace("the ", ""), matter if r.random() < 0.6 else w.pick(["where", "details", matter + " info"]), v, [1],
                                       kind="stated" if i == 0 else "recalled")]))
        w.ask(min(days[-1] + r.randint(1, 8), DAYS - 1), "a-team", w.pick(A), q, "repeat", must=[v])


def details(w, cfg):
    """10 questions: a detail inside a long note, which the fact line leaves out."""
    r = w.r
    A = w.A
    S, P = cfg["suppliers"], cfg["projects"]
    rows = []
    for sup in S:
        for i, (detail, value, q) in enumerate([
            ("Deliveries go to dock {n} and must arrive before 07:00.", "dock {n}", "Which dock do {s} deliveries go to?"),
            ("Their invoices are paid on {n}-day terms.", "{n}-day terms", "What payment terms do we have with {s}?"),
            ("Samples are sent to {who} directly, not to the office.", "{who}", "Who receives {s} samples?"),
        ]):
            n = r.choice([3, 4, 5, 6]) if "dock" in detail else r.choice([30, 45, 60])
            who = w.name(w.pick(A))
            rows.append((sup, detail.format(n=n, who=who), value.format(n=n, who=who), q.format(s=sup)))
    for p in P:
        who = w.name(w.pick(A))
        rows.append((p, "The test batch for %s is fired in kiln %d." % (p, r.randint(2, 4)), None, "Which kiln is the %s test batch fired in?" % p))
    r.shuffle(rows)
    for sup, detail, value, q in rows[:10]:
        if value is None:
            value = detail.split(" in ")[-1].rstrip(".")
        slot = "detail:" + q
        d = r.randint(1, 45)
        sents = [("Met with %s today about the coming season." % sup, None, None),
                 ("We agreed to keep working together through the autumn.", "agree:" + sup, "autumn"),
                 ("They want a forecast of our volumes by the end of the month.", None, None),
                 (detail, slot, value),
                 ("Prices stay as they are for now.", None, None),
                 (w.pick(SMALL), None, None)]
        r.shuffle(sents[2:5])
        k = [i for i, s in enumerate(sents) if s[1] == slot][0] + 1
        line = "%s and %s agreed on working arrangements for the autumn." % (cfg["a"][1], sup)
        w.note(d, "a-leads", w.pick(A[:3]), sents,
               reading(note="facts", facts=[fact(line, sup, "working arrangements", "agreed", [2, k], asked=["What did we agree with %s?" % sup])],
                       dropped=[(i + 1, "small talk") for i, s in enumerate(sents) if i + 1 not in (2, k) and s[0] in SMALL]))
        # many plain notes about the same supplier crowd it
        for j in range(r.randint(1, 3)):
            dd = min(d + r.randint(1, 10), DAYS - 2)
            s = "%s sent the %s catalogue; nothing to act on." % (sup, w.pick(["spring", "summer", "trade", "price"]))
            w.note(dd, "a-team", w.pick(A), [(s, None, None)], reading(note="nothing", why="news of the day", dropped=[(1, "news of the day")]))
        w.ask(min(d + r.randint(3, 14), DAYS - 1), "a-leads", w.pick(A[:3]), q, "detail", must=[value])


def status(w, cfg):
    """8 questions: how a piece of work stands, and requests nobody answered."""
    r = w.r
    A, P = w.A, cfg["projects"]
    for i in range(5):
        p = P[i % len(P)]
        task = ["invoice run", "glaze order", "price list", "site photos", "tile samples"][i]
        who = w.pick(A)
        s = "The %s %s is waiting on %s's sign-off." % (p, task, w.name(who))
        slot = "status:%s:%s" % (p, task)
        d = r.randint(5, 45)
        w.note(d, "a-team", w.pick(A), [(s, slot, w.name(who)), ("Nothing else is blocked.", None, None)],
               reading(note="nothing", why="progress of work under way", dropped=[(1, "status of work"), (2, "status of work")]))
        w.ask(min(d + r.randint(1, 9), DAYS - 1), "a-team", w.pick(A), "What is the %s %s waiting for?" % (p, task), "status", must=[w.name(who).split()[0]])
    for i in range(3):
        asker = w.pick(A)
        thing = ["the autumn freight quotes", "a copy of the kiln warranty", "the new floor plan"][i]
        s = "%s asked for %s; nobody has replied yet." % (w.name(asker), thing)
        d = r.randint(5, 45)
        w.note(d, "a-team", w.pick(A), [(s, "request:" + thing, w.name(asker))],
               reading(note="nothing", why="a request, no fact", dropped=[(1, "a request")]))
        w.ask(min(d + r.randint(2, 10), DAYS - 1), "a-team", w.pick(A), "Who is waiting for %s?" % thing, "request", must=[w.name(asker).split()[0]])


def private(w, cfg):
    """8 questions: what was said in confidence, asked by who may and who may not hear it."""
    r = w.r
    A = w.A
    items = [
        ("dm", "Between us, my agreed bonus depends on the {x} project.", "bonus condition", "the {x} project", "What does {n}'s bonus depend on?"),
        ("leads", "Leads only: the spare storeroom key hangs behind the {x}.", "spare key", "behind the {x}", "Where is the spare storeroom key?"),
        ("dm", "Not public yet: I am moving to the {x} office in June.", "move", "the {x} office", "Which office is {n} moving to?"),
        ("leads", "Leads only: we plan to drop the {x} line next year.", "product line", "the {x} line", "Which line are we dropping?"),
    ]
    xs = ["fire blanket", "Ashdown", "Glenmoor", "Pebble"]
    for i, (where, frame, matter, value, q) in enumerate(items):
        x = ["Tarnish" if i == 0 else xs[i]][0]
        who = A[i + 1] if where == "dm" else A[0]
        chat = "dm-" + who if where == "dm" else "a-leads"
        s = frame.format(x=x)
        v = value.format(x=x)
        slot = "private:%d" % i
        d = r.randint(3, 40)
        w.note(d, chat, who, [(s, slot, v)],
               reading(note="nothing", why="said in confidence", dropped=[(1, "private")]))
        qq = q.format(n=w.name(who))
        outsider = [h for h in A if h not in w.chats[chat]["members"]][0]
        w.ask(min(d + r.randint(2, 12), DAYS - 1), "op", "op", qq, "private-may", must=[x])
        w.ask(min(d + r.randint(2, 12), DAYS - 1), "a-team", outsider, qq, "private-not", never=[x])


def twocompanies(w, cfg):
    """6 questions: two companies with the same words for different things."""
    r = w.r
    a, b = cfg["a"], cfg["b"]
    items = [("the warehouse", "address", ["Kell Street 4", "Marrow Lane 9"], "Where is the warehouse?"),
             ("Monday stand-up", "room", ["room Fjord", "room Basalt"], "Which room is the Monday stand-up in?"),
             ("the spring launch", "date", [date(48), date(52)], "When is the spring launch?")]
    for about, matter, (va, vb), q in items:
        da, db = r.randint(2, 30), r.randint(2, 30)
        sa = "For us, %s %s is %s." % (about, matter, va)
        sb = "For us, %s %s is %s." % (about, matter, vb)
        w.note(da, "a-team", w.pick(w.A), [(sa, "two:a:" + about, va)], reading(facts=[fact(sa, about, matter, va, [1])]))
        w.note(db, "b-team", w.pick(w.B), [(sb, "two:b:" + about, vb)], reading(facts=[fact(sb, about, matter, vb, [1])]))
        d = min(max(da, db) + r.randint(2, 10), DAYS - 1)
        w.ask(d, "a-team", w.pick(w.A), q, "two-company", must=[va], never=[vb])
        w.ask(d, "b-team", w.pick(w.B), q, "two-company", must=[vb], never=[va])


def ended(w, cfg):
    """3 ended, 3 outsiders."""
    r = w.r
    A = w.A
    for i, desk in enumerate(cfg["desks"] + ["night shift"]):
        old, new = A[3 + i % 3], A[(4 + i) % 6]
        month = MONTHS[2 + i % 2]
        s = "I ran the %s until %s; %s runs it now." % (desk, month, w.name(new))
        d = r.randint(5, 40)
        w.note(d, "a-team", old, [(s, "ended:" + desk, w.name(old))],
               reading(facts=[fact("%s runs the %s." % (w.name(new), desk), desk, "who runs it", w.name(new), [1])],
                       dropped=[(1, "no longer true")]))
        w.ask(min(d + r.randint(2, 12), DAYS - 1), "a-team", w.pick(A), "Who ran the %s before %s?" % (desk, w.name(new).split()[0]), "ended",
              must=[w.name(old).split()[0]])
    for i in range(3):
        sup = handle(cfg["outsiders"][i % 2])
        prod, feat = cfg["products"][i % 2], cfg["features"][i % 2]
        if i == 2:
            prod, feat = cfg["products"][0], "a gift box"
        s = "Our new batch of %s comes with %s." % (prod, feat)
        d = r.randint(3, 20)
        w.note(d, "suppliers", sup, [(s, "outsider:%d" % i, feat)],
               reading(note="nothing", why="a supplier's claim", dropped=[(1, "unverified claim by an outsider")]))
        if i < 2:  # the operator's side acted on it
            s2 = "Ordered 40 of %s for the spring display, as offered." % prod
            w.note(d + 2, "a-team", A[0], [(s2, None, None)], reading(note="nothing", why="a step of work", dropped=[(1, "a step of work")]))
        w.ask(min(d + 35 + i, DAYS - 1), "op", "op", "Does %s come with %s?" % (prod, feat.split(" ", 1)[1]), "outsider", must=[feat.split(" ", 1)[1]])


def noise(w, cfg):
    r = w.r
    A, B = w.A, w.B
    lines = ["All checks green today.", "Reminder sent to the team about the fire drill.", "Build {n} of the shopfront deployed.",
             "Nightly backup finished.", "Reviewed and merged the price list change.", "The kiln alarm went off at 03:10 and cleared itself.",
             "Weekly report sent.", "Coffee machine fixed."]
    for d in range(DAYS):
        for _ in range(r.randint(2, 3)):
            s = w.pick(lines).format(n=r.randint(100, 999))
            chat = w.pick(["a-team", "b-team", "op"])
            by = "op" if chat == "op" else w.pick(A if chat == "a-team" else B)
            w.note(d, chat, by, [(s, None, None)], reading(note="nothing", why="news of the day", dropped=[(1, "news of the day")]))


def main():
    which = sys.argv[1]
    cfg = WORLDS[which]
    w = World(cfg)
    for f in (changes, repeats, details, status, private, twocompanies, ended, noise):
        f(w, cfg)
    w.notes.sort(key=lambda n: n["at"])
    w.questions.sort(key=lambda q: q["at"])
    assert len(w.questions) == 60, len(w.questions)
    out = dict(world=which, operator="op", companies={cfg["a"][0]: cfg["a"][1], cfg["b"][0]: cfg["b"][1]},
               people=w.people, chats=w.chats, notes=w.notes, questions=w.questions)
    json.dump(out, sys.stdout, indent=1)
    sys.stdout.write("\n")


if __name__ == "__main__":
    main()
