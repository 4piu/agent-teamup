-- AT-368: a member's optional picture family. A member that already chose a
-- picture (a seed) keeps how it looks today: that was the thumbs style.
ALTER TABLE members ADD COLUMN avatar_family TEXT
    CHECK (avatar_family IS NULL OR (length(avatar_family) BETWEEN 1 AND 32
                                     AND avatar_family NOT GLOB '*[^a-z0-9-]*'));
UPDATE members SET avatar_family = 'thumbs' WHERE avatar_seed IS NOT NULL;
