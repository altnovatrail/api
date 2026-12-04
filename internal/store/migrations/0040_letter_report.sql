-- A problem report on the portrait's letter: of no attempt, its words the letter's paragraphs and
-- books as app showed them, up to 8000 characters, since api keeps none but the profile's last
-- letter, which a new one replaces; the words of every other reply stay up to 4000.
-- contract: the release before this one writes no report on the portrait's letter.

-- +goose Up

ALTER TABLE problem_reports
    DROP CONSTRAINT problem_reports_reply_check,
    ADD CONSTRAINT problem_reports_reply_check
        CHECK (reply IN ('rung', 'explained_differently', 'correct_answer', 'essay_feedback', 'opening', 'answer',
            'portrait_letter')),
    DROP CONSTRAINT problem_reports_words_check,
    ADD CONSTRAINT problem_reports_words_check
        CHECK (char_length(words) BETWEEN 1 AND CASE WHEN reply = 'portrait_letter' THEN 8000 ELSE 4000 END),
    ADD CONSTRAINT problem_reports_letter_attempt CHECK (reply <> 'portrait_letter' OR attempt_id IS NULL);
