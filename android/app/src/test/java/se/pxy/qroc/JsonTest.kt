// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package se.pxy.qroc

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Test
import se.pxy.qroc.Token.Kind

class JsonTest {
    @Test
    fun laysOutNestedValues() {
        val text = """ {"a":[1,{"b" : null}],"c":{},"d":[ ],"e":"x, y"}""" + "\n"
        val expected = """
            {
              "a": [
                1,
                {
                  "b": null
                }
              ],
              "c": {},
              "d": [],
              "e": "x, y"
            }
        """.trimIndent()
        assertEquals(expected, layOut(text))
    }

    @Test
    fun tellsNamesFromValues() {
        val kinds = formatJson("""{"a":"a","b":-1.5e+3,"c":[true]}""")!!
            .filter { it.kind != Kind.PLAIN }
        val expected = listOf(
            Token(Kind.NAME, "\"a\""), Token(Kind.STRING, "\"a\""),
            Token(Kind.NAME, "\"b\""), Token(Kind.NUMBER, "-1.5e+3"),
            Token(Kind.NAME, "\"c\""), Token(Kind.WORD, "true"),
        )
        assertEquals(expected, kinds)
    }

    @Test
    fun keepsValuesAsTheyAre() {
        val values = listOf(
            "0", "-0", "1.0", "12345678901234567890.10", "1E400", "\"\"", "\"\\u00e5\\n\\\"\\/\"",
            "\"åäö 漢字 🐊\"", "false",
        )
        for (value in values) assertEquals(value, layOut(" $value "))
        // Names that occur twice are valid, and both are shown.
        assertEquals("{\n  \"a\": 1,\n  \"a\": 2\n}", layOut("""{"a":1,"a":2}"""))
    }

    @Test
    fun showsHiddenCharacters() {
        val hidden = mapOf(
            "\u202E" to "\\u202e", "\u200B" to "\\u200b", "\u007F" to "\\u007f", "\u009B" to "\\u009b",
            "\u2028" to "\\u2028", "\uFEFF" to "\\ufeff", "\u034F" to "\\u034f", "\u115F" to "\\u115f",
            "\u180B" to "\\u180b", "\u3164" to "\\u3164", "\uFE0F" to "\\ufe0f", "\uFFA0" to "\\uffa0",
            "\uDB40\uDC41" to "\\udb40\\udc41", "\uDB40\uDD00" to "\\udb40\\udd00",
        )
        for ((text, shown) in hidden) assertEquals("\"a${shown}b\"", escape("\"a${text}b\""))
        for (text in listOf("\"åäö 漢字 🐊\"", "\"\\u202e\\n\"", "\"אב\"", "é́")) assertEquals(text, escape(text))
    }

    @Test
    fun limitsReceivedTextAfterEscaping() {
        assertEquals(TextPreview("a\n\\u0001🐊", false), textPreview("a\n\u0001🐊"))
        val line = "x".repeat(4096)
        assertEquals(TextPreview(line, false), textPreview(line))
        assertEquals(TextPreview(line + "…", true), textPreview(line.repeat(16)))
        assertEquals(TextPreview("\\u0001".repeat(682) + "…", true), textPreview("\u0001".repeat(65536)))

        val prefix = line.dropLast(1)
        assertEquals(TextPreview(prefix + "…", true), textPreview(prefix + "🐊"))
        assertEquals(TextPreview(prefix + "…", true), textPreview(prefix + "\uDB40\uDC41"))
    }

    @Test
    fun acceptsDeepNesting() {
        val depth = 1500
        assertNotNull(formatJson("[".repeat(depth) + "]".repeat(depth)))
    }

    @Test
    fun rejectsAnythingElse() {
        val invalid = listOf(
            "", " ", "text", "https://example.com", "{", "}", "[", "]", "[1", "{]", "[}", "{\"a\"}",
            "{\"a\":}", "{\"a\":1,}", "{,}", "[1,]", "[,1]", "[1 2]", "[1:2]", "{1:2}", "{a:1}",
            "{'a':1}", "{\"a\" 1}", "{\"a\"::1}", "{\"a\":1 \"b\":2}", "{\"a\":1}}", "1 2", "1,", ",",
            ":", "\"a\":1", "01", "-", "+1", ".5", "1.", "1e", "0x10", "NaN", "Infinity", "True",
            "nul", "nullx", "1a", "\"", "\"a", "\"\\\"", "\"\\", "\"\\x\"", "\"\\u12\"", "\"\\u12g4\"",
            "\"a\nb\"", "\"\t\"", "// a\n1", "\uFEFF1", "\u00A01", "١",
        )
        for (text in invalid) assertNull(text, formatJson(text))
    }

    private fun layOut(text: String) = formatJson(text)?.joinToString("") { it.text }
}
