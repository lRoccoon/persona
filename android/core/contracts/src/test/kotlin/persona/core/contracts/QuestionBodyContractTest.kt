package persona.core.contracts

import kotlinx.serialization.encodeToString
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class QuestionBodyContractTest {
    @Test fun questionBodyAndMarkdownHeadlineRoundTripIndependently() {
        val card = JsonCodec.decodeFromString<Interaction>(
            """{
              "id":"request", "kind":"question", "format":"markdown",
              "questions":[
                {"question":"Approve **this**?", "body":"First line\nSecond line", "options":[{"label":"Yes"}]},
                {"question":"Read the draft?", "body":"**Draft**\n\nNext paragraph", "body_format":"markdown"}
              ]
            }""",
        )
        val (first, second) = checkNotNull(card.questions)
        assertEquals("markdown", card.format)
        assertEquals("Approve **this**?", first.question)
        assertEquals("First line\nSecond line", first.body)
        assertEquals("Yes", first.options.single().label)
        assertNull(first.bodyFormat)
        assertEquals("**Draft**\n\nNext paragraph", second.body)
        assertEquals("markdown", second.bodyFormat)
        assertEquals(card, JsonCodec.decodeFromString<Interaction>(JsonCodec.encodeToString(card)))
    }

    @Test fun oldQuestionsHaveNoBodyOrFormat() {
        val card = JsonCodec.decodeFromString<Interaction>(
            """{"id":"request","kind":"question","questions":[{"question":"Continue?"}]}""",
        )
        val question = checkNotNull(card.questions).single()
        assertEquals("Continue?", question.question)
        assertNull(card.format)
        assertNull(question.body)
        assertNull(question.bodyFormat)
    }
}
