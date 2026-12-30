// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package se.pxy.qroc

/** Deeper levels aren't indented further, as nothing would fit on the screen. */
private const val MAX_INDENT = 12

private val NUMBER = Regex("""-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?""")

private const val HEX_DIGITS = "0123456789abcdefABCDEF"

/** A part of a JSON text. Punctuation and whitespace are [Kind.PLAIN]. */
data class Token(val kind: Kind, val text: String) {
    enum class Kind { PLAIN, NAME, STRING, NUMBER, WORD }
}

/**
 * Lays out a JSON text with one value per line, or returns null if it isn't
 * valid. Only the whitespace between the values changes. Android's own reader
 * accepts much that isn't JSON, and changes the values that it reads.
 */
fun formatJson(text: String): List<Token>? {
    val tokens = mutableListOf<Token>()
    // The characters that will close the open objects and arrays.
    val closers = ArrayDeque<Char>()
    var expected = Expected.VALUE
    var at = 0

    fun add(kind: Token.Kind, end: Int) {
        tokens += Token(kind, text.substring(at, end))
        at = end
    }
    fun space(s: String) {
        tokens += Token(Token.Kind.PLAIN, s)
    }
    fun newLine() = space("\n" + "  ".repeat(minOf(closers.size, MAX_INDENT)))

    while (at < text.length) {
        val c = text[at]
        val first = expected == Expected.FIRST_NAME || expected == Expected.FIRST_VALUE
        val name = expected == Expected.FIRST_NAME || expected == Expected.NAME
        val value = expected == Expected.FIRST_VALUE || expected == Expected.VALUE
        when {
            c in " \t\n\r" -> at++
            c == closers.lastOrNull() && (first || expected == Expected.END) -> {
                closers.removeLast()
                if (!first) newLine()
                add(Token.Kind.PLAIN, at + 1)
                expected = Expected.END
            }
            c == ',' && expected == Expected.END && closers.isNotEmpty() -> {
                add(Token.Kind.PLAIN, at + 1)
                newLine()
                expected = if (closers.last() == '}') Expected.NAME else Expected.VALUE
            }
            c == ':' && expected == Expected.COLON -> {
                add(Token.Kind.PLAIN, at + 1)
                space(" ")
                expected = Expected.VALUE
            }
            value && (c == '{' || c == '[') -> {
                if (first) newLine()
                add(Token.Kind.PLAIN, at + 1)
                closers.addLast(if (c == '{') '}' else ']')
                expected = if (c == '{') Expected.FIRST_NAME else Expected.FIRST_VALUE
            }
            (name || value) && c == '"' -> {
                if (first) newLine()
                add(if (name) Token.Kind.NAME else Token.Kind.STRING, stringEnd(text, at) ?: return null)
                expected = if (name) Expected.COLON else Expected.END
            }
            value -> {
                var end = at
                while (end < text.length && text[end] !in " \t\n\r,:[]{}\"") end++
                val rest = text.substring(at, end)
                val kind = when {
                    rest in listOf("true", "false", "null") -> Token.Kind.WORD
                    rest.matches(NUMBER) -> Token.Kind.NUMBER
                    else -> return null
                }
                if (first) newLine()
                add(kind, at + rest.length)
                expected = Expected.END
            }
            else -> return null
        }
    }
    return if (expected == Expected.END && closers.isEmpty()) tokens else null
}

/**
 * Writes control characters, invisible ones and those that change the direction
 * of text as JSON does with \u. The receiver does the same.
 */
fun escape(text: String): String = buildString {
    for (c in text.codePoints()) appendEscaped(c)
}

private fun StringBuilder.appendEscaped(c: Int) {
    if (isHidden(c)) {
        for (unit in Character.toChars(c)) append("\\u%04x".format(unit.code))
    } else {
        appendCodePoint(c)
    }
}

internal data class TextPreview(val display: String, val truncated: Boolean)

/** Limit layout work on the UI thread, including the space taken by escape sequences. */
internal fun textPreview(text: String): TextPreview {
    val display = StringBuilder()
    for (c in text.codePoints()) {
        val start = display.length
        if (c == '\n'.code) display.append('\n') else display.appendEscaped(c)
        if (display.length > 4096) {
            return TextPreview(display.substring(0, start) + "…", truncated = true)
        }
    }
    return TextPreview(display.toString(), truncated = false)
}

private fun isHidden(c: Int) = when (Character.getType(c).toByte()) {
    Character.CONTROL, Character.FORMAT, Character.LINE_SEPARATOR, Character.PARAGRAPH_SEPARATOR -> true
    else -> IGNORABLE.any { c in it }
}

/** The other characters that Unicode calls default ignorable. */
private val IGNORABLE = listOf(
    0x034F..0x034F, 0x115F..0x1160, 0x17B4..0x17B5, 0x180B..0x180F, 0x2065..0x2065, 0x3164..0x3164,
    0xFE00..0xFE0F, 0xFFA0..0xFFA0, 0xFFF0..0xFFF8, 0xE0000..0xE0FFF,
)

/** What may come next. The first name or value may also be missing. */
private enum class Expected { FIRST_NAME, NAME, COLON, FIRST_VALUE, VALUE, END }

/** Returns where the string that begins at [start] ends, or null if it doesn't. */
private fun stringEnd(text: String, start: Int): Int? {
    var at = start + 1
    while (at < text.length) {
        val c = text[at]
        at += when {
            c == '"' -> return at + 1
            c < ' ' -> return null
            c != '\\' -> 1
            at + 1 == text.length -> return null
            text[at + 1] in "\"\\/bfnrt" -> 2
            text[at + 1] == 'u' && at + 6 <= text.length &&
                text.substring(at + 2, at + 6).all { it in HEX_DIGITS } -> 6
            else -> return null
        }
    }
    return null
}
