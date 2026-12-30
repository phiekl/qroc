// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package se.pxy.qroc

import com.google.zxing.BarcodeFormat
import com.google.zxing.EncodeHintType
import com.google.zxing.common.BitMatrix
import com.google.zxing.qrcode.QRCodeWriter
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNull
import org.junit.Test
import kotlin.random.Random

class QrTest {
    @Test
    fun keepsTheTextAsItIs() {
        val texts = listOf(
            "https://example.com/?code=1234&x=y",
            " text with whitespace \r\n",
            "åäö 漢字 🐊",
            // A part of this code looks like one of its corners.
            "0123456789".repeat(100),
        )
        for (text in texts) assertEquals(text, decode(encode(text)))
    }

    @Test
    fun keepsBinaryBytes() {
        val bytes = ByteArray(256) { it.toByte() }
        val text = bytes.toString(Charsets.ISO_8859_1)
        val code = QRCodeWriter().encode(text, BarcodeFormat.QR_CODE, 640, 640)
        val image = ByteArray(640 * 640) { if (code[it % 640, it / 640]) 0 else -1 }
        assertArrayEquals(bytes, decodePayload(image, 640, 640, 640))
    }

    @Test
    fun keepsBytesNextToKanji() {
        for (parts in listOf(
            listOf("東京", " café"),
            listOf("é ", "東京"),
            listOf("東京", " café ", "漢字", " åäö"),
            // Kanji mode has these two, which are also in Latin-1.
            listOf("東京×÷漢字", " café"),
            listOf("TOKYO 12345", " café"),
        )) {
            // The encoder uses kanji mode where it can. It writes Latin-1 as
            // bytes without an encoding, which is how to get UTF-8 in there.
            val text = parts.joinToString("") {
                if (it.any { c -> c in "éåäö" }) it.toByteArray().toString(Charsets.ISO_8859_1) else it
            }
            val compact = mapOf(EncodeHintType.QR_COMPACT to true)
            assertEquals(parts.joinToString(""), decode(encode(text, hints = compact)))
            // The same text with an explicit encoding.
            val labelled = compact + (EncodeHintType.CHARACTER_SET to "UTF-8")
            assertEquals(text, decode(encode(text, hints = labelled)))
        }
    }

    @Test
    fun keepsTextThatLooksLikeOtherBytes() {
        // Kanji mode has the multiplication sign. The encoder writes the last
        // letter as a labelled byte, which is that sign in Latin-1.
        val compact = mapOf(EncodeHintType.QR_COMPACT to true)
        assertEquals("東京×京都ط", decode(encode("東京×京都ط", hints = compact)))
        // Without a label these bytes aren't UTF-8.
        for (hints in listOf(compact, compact + (EncodeHintType.CHARACTER_SET to "ISO-8859-1"))) {
            assertEquals("東京 café", decode(encode("東京 café", hints = hints)))
        }
    }

    @Test
    fun readsEveryByteInTwoWays() {
        for (byte in 128..255) {
            val (latin, other) = listOf("ISO-8859-1", "KOI8-R").map {
                byteArrayOf(byte.toByte()).toString(charset(it))
            }
            assertEquals(1, other.length)
            assertNotEquals(latin, other)
        }
    }

    @Test
    fun readsRotatedCodes() {
        val code = encode("text")
        repeat(3) {
            code.rotate90()
            assertEquals("text", decode(code))
        }
    }

    @Test
    fun readsInvertedCodes() {
        assertEquals("text", decode(encode("text"), dark = 230, light = 20))
    }

    @Test
    fun skipsThePaddingOfRows() {
        assertEquals("text", decode(encode("text"), padding = 32))
    }

    @Test
    fun readsDenseCodesInNoisyImages() {
        val random = Random(1)
        val text = String(CharArray(1000) { random.nextInt(33, 123).toChar() })
        assertEquals(text, decode(encode(text, size = 1100), dark = 60, light = 190, noise = 50))
    }

    @Test
    fun findsNothingInAnEmptyImage() {
        assertNull(decodeQr(ByteArray(640 * 480), 640, 640, 480))
    }

    private fun encode(
        text: String,
        size: Int = 640,
        hints: Map<EncodeHintType, Any> = mapOf(EncodeHintType.CHARACTER_SET to "UTF-8"),
    ): BitMatrix = QRCodeWriter().encode(text, BarcodeFormat.QR_CODE, size, size, hints)

    /** Draws a code as a camera would deliver it and decodes that. */
    private fun decode(
        code: BitMatrix,
        dark: Int = 20,
        light: Int = 230,
        padding: Int = 0,
        noise: Int = 0,
    ): String? {
        val stride = code.width + padding
        val luma = ByteArray(stride * code.height)
        val random = Random(1)
        for (y in 0 until code.height) {
            for (x in 0 until code.width) {
                val level = if (code[x, y]) dark else light
                val change = random.nextInt(-noise, noise + 1)
                luma[y * stride + x] = (level + change).coerceIn(0, 255).toByte()
            }
        }
        return decodeQr(luma, stride, code.width, code.height)
    }
}
