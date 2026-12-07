#!/usr/bin/env python3
"""room-ui-scale: grow a scratch room copy to N times its history, from its own message shapes.

Usage: scale10.py <room.sqlite3> <attachments-dir> [factor=10]

Each extra round clones every message of the copy (same channel, sender, text, priority,
reply chains, recipients, receipts, attachments with hard-linked files, mentions, answered
or withdrawn question forms) under new IDs and new, increasing sequences. Times are
shifted so the newest round sits on the original times and older rounds lie before it.
Writes shape.json beside the database (counts per channel, attachments, questions).
Run only on a stopped scratch room's copy, never on a live room.
"""
import json, os, random, sqlite3, sys

ALPHA = "0123456789abcdefghjkmnpqrstvwxyz"
rnd = random.Random(453)


def new_id(prefix):
    return prefix + "".join(rnd.choice(ALPHA) for _ in range(26))


def main():
    db_path, att_dir = sys.argv[1], sys.argv[2]
    factor = int(sys.argv[3]) if len(sys.argv) > 3 else 10
    db = sqlite3.connect(db_path)
    db.row_factory = sqlite3.Row
    db.execute("PRAGMA foreign_keys=ON")
    db.execute("PRAGMA journal_mode=WAL")
    mn, mx = db.execute("select min(created_at_us), max(created_at_us) from messages").fetchone()
    step = (mx - mn) + 3_600_000_000  # span + 1 h
    base_next = db.execute("select next from project_sequence").fetchone()[0]
    msgs = db.execute("select * from messages order by accepted_sequence").fetchall()
    recips = {}
    for r in db.execute("select * from message_recipients"):
        recips.setdefault(r["message_id"], []).append(r)
    receipts = {}
    for r in db.execute("select * from message_receipts"):
        receipts.setdefault(r["message_id"], []).append(r)
    atts = {}
    for r in db.execute("select * from message_attachments order by position"):
        atts.setdefault(r["message_id"], []).append(r)
    mentions = {}
    for r in db.execute("select * from message_mentions order by position"):
        mentions.setdefault(r["message_id"], []).append(r)
    qb = {r["message_id"]: r for r in db.execute("select * from question_batches where state<>'open'")}
    # originals move back so the last round sits on the original times
    db.execute("begin")
    db.execute("update messages set created_at_us=created_at_us-?", ((factor - 1) * step,))
    db.execute("commit")
    nxt = base_next
    mcols = [c[1] for c in db.execute("pragma table_info(messages)")]
    for k in range(1, factor):
        shift = -(factor - 1 - k) * step
        idmap = {}
        db.execute("begin")
        order = []
        for m in msgs:
            idmap[m["message_id"]] = new_id("msg_")
        seqmap = {}
        for m in msgs:
            seqmap[m["message_id"]] = nxt
            nxt += 1
        for m in msgs:
            d = dict(m)
            d["message_id"] = idmap[m["message_id"]]
            d["accepted_sequence"] = seqmap[m["message_id"]]
            d["created_at_us"] = m["created_at_us"] + shift
            d["reply_to_message_id"] = idmap.get(m["reply_to_message_id"]) if m["reply_to_message_id"] else None
            d["regarding_message_id"] = idmap.get(m["regarding_message_id"], m["regarding_message_id"]) if m["regarding_message_id"] else None
            d["reply_by_us"] = None
            db.execute("insert into messages(%s) values (%s)" % (",".join(mcols), ",".join("?" * len(mcols))), [d[c] for c in mcols])
        for m in msgs:
            mid, nid, nseq = m["message_id"], idmap[m["message_id"]], seqmap[m["message_id"]]
            for r in recips.get(mid, []):
                db.execute("insert into message_recipients(message_id,recipient_member_id,accepted_sequence) values (?,?,?)", (nid, r["recipient_member_id"], nseq))
            for r in receipts.get(mid, []):
                db.execute("insert into message_receipts(message_id,member_id,accepted_sequence,seen_at_us,reply_state,replied_at_us,open_reply_by_us,channel_id,owes_reply) values (?,?,?,?,?,?,NULL,?,0)",
                           (nid, r["member_id"], nseq, r["seen_at_us"] if r["seen_at_us"] is not None else m["created_at_us"] + shift + 1000000, r["reply_state"] if r["reply_state"] == "replied" else None, r["replied_at_us"], r["channel_id"]))
            for a in atts.get(mid, []):
                aid = new_id("att_")
                db.execute("insert into message_attachments(attachment_id,message_id,position,file_name,media_type,size_bytes,sha256,removed_at_us,removed_by_member_id,accepted_sequence) values (?,?,?,?,?,?,?,?,?,?)",
                           (aid, nid, a["position"], a["file_name"], a["media_type"], a["size_bytes"], a["sha256"], a["removed_at_us"], a["removed_by_member_id"], nseq))
                src = os.path.join(att_dir, a["attachment_id"])
                if os.path.exists(src):
                    os.link(src, os.path.join(att_dir, aid))
            for t in mentions.get(mid, []):
                db.execute("insert into message_mentions(message_id,position,start,length,kind,target_id,source,rule_id,created_at_us,accepted_sequence) values (?,?,?,?,?,?,?,?,?,?)",
                           (nid, t["position"], t["start"], t["length"], t["kind"], t["target_id"], t["source"], t["rule_id"], t["created_at_us"] + shift, nseq))
            q = qb.get(mid)
            if q:
                reply = idmap.get(q["reply_message_id"]) if q["reply_message_id"] else None
                if q["state"] == "answered" and reply is None:
                    continue
                closed = seqmap.get(q["reply_message_id"], nseq) if q["reply_message_id"] else nseq
                db.execute("insert into question_batches(message_id,answerer_member_id,state,questions_json,answers_json,created_sequence,closed_sequence,closed_by_member_id,closed_at_us,reply_status,reply_message_id) values (?,?,?,?,?,?,?,?,?,?,?)",
                           (nid, q["answerer_member_id"], q["state"], q["questions_json"], q["answers_json"], nseq, closed, q["closed_by_member_id"], (q["closed_at_us"] or 0) + shift, q["reply_status"], reply))
        db.execute("commit")
        print("round", k, "done, next sequence", nxt, flush=True)
    db.execute("update project_sequence set next=?", (nxt,))
    db.commit()
    shape = {
        "factor": factor,
        "messages": db.execute("select count(*) from messages").fetchone()[0],
        "attachments": db.execute("select count(*) from message_attachments").fetchone()[0],
        "question_batches": db.execute("select count(*) from question_batches").fetchone()[0],
        "recipients": db.execute("select count(*) from message_recipients").fetchone()[0],
        "per_channel": {r[0]: r[1] for r in db.execute("select channel_id,count(*) from messages group by 1 order by 2 desc")},
        "fts_rows": db.execute("select count(*) from messages_fts").fetchone()[0],
    }
    json.dump(shape, open(os.path.join(os.path.dirname(os.path.abspath(db_path)), "shape.json"), "w"), indent=1)
    db.execute("PRAGMA wal_checkpoint(TRUNCATE)")
    print(json.dumps({k: v for k, v in shape.items() if k != "per_channel"}))


main()
