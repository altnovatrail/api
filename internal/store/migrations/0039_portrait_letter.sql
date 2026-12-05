-- The portrait's letter: of each profile, its last letter alone, which a new one replaces and the
-- deletion of the profile deletes by its cascade. Its three paragraphs, each an array of pieces —
-- words, or the name of a skill by its full ID or of an area by its code, with the words written
-- for it —, its books, none to three, each by its module, title and author with why, the skill
-- where it is hard, when it was written, the language it is written in, and the tasks and the
-- essays of the window it rests on. It keeps no time zone: the month and the day of a letter are
-- counted from when it was written by the zone of the request that reads it. The letter's words go
-- to no log.

-- +goose Up

CREATE TABLE portrait_letters (
    profile_id uuid PRIMARY KEY REFERENCES profiles (id) ON DELETE CASCADE,
    written_at timestamptz NOT NULL,
    language text NOT NULL CHECK (char_length(language) BETWEEN 1 AND 64),
    paragraphs jsonb NOT NULL CHECK (jsonb_typeof(paragraphs) = 'array' AND jsonb_array_length(paragraphs) = 3),
    books jsonb NOT NULL CHECK (jsonb_typeof(books) = 'array' AND jsonb_array_length(books) <= 3),
    hard_skill text CHECK (char_length(hard_skill) BETWEEN 1 AND 512),
    task_count integer NOT NULL CHECK (task_count >= 0),
    essay_count integer NOT NULL CHECK (essay_count >= 0)
);
