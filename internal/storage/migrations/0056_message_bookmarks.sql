CREATE TABLE message_bookmarks (
    member_id TEXT NOT NULL REFERENCES members(member_id),
    message_id TEXT NOT NULL REFERENCES messages(message_id),
    bookmarked_at_us INTEGER NOT NULL,
    PRIMARY KEY (member_id, message_id)
) WITHOUT ROWID;

CREATE INDEX message_bookmarks_by_time
    ON message_bookmarks (member_id, bookmarked_at_us DESC, message_id DESC);

CREATE INDEX message_bookmarks_by_message ON message_bookmarks (message_id);
