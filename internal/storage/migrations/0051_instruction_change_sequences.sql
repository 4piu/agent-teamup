-- Keep the latest instruction change after its event is pruned.
ALTER TABLE room_instructions
    ADD COLUMN changed_sequence INTEGER NOT NULL DEFAULT 0 CHECK (changed_sequence >= 0);
ALTER TABLE channel_instructions
    ADD COLUMN changed_sequence INTEGER NOT NULL DEFAULT 0 CHECK (changed_sequence >= 0);

UPDATE room_instructions SET changed_sequence = coalesce(
    (SELECT max(sequence) FROM durable_events
     WHERE event_type = 'room.instructions.updated' AND affected_entity_type = 'room'),
    (SELECT floor FROM project_sequence WHERE singleton = 1)
);

UPDATE channel_instructions AS instruction SET changed_sequence = coalesce(
    (SELECT max(sequence) FROM durable_events
     WHERE event_type = 'channel.instructions.updated' AND affected_entity_type = 'channel'
       AND affected_entity_id = instruction.channel_id),
    (SELECT floor FROM project_sequence WHERE singleton = 1)
);
