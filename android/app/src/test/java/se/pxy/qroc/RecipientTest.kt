// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package se.pxy.qroc

import com.google.zxing.BarcodeFormat
import com.google.zxing.EncodeHintType
import com.google.zxing.qrcode.QRCodeWriter
import com.google.zxing.qrcode.decoder.ErrorCorrectionLevel
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.ByteArrayOutputStream
import java.io.IOException
import java.io.InputStream
import java.security.MessageDigest
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit

class RecipientTest {
    @Test
    fun acceptsPostQuantumKeys() {
        assertTrue(isPublicKey(KEY))
        assertEquals(KEY, canonicalRecipientKey(KEY))
        assertEquals(KEY, canonicalRecipientKey(KEY.uppercase()))
    }

    @Test
    fun rejectsBareKeysForPairing() {
        assertNull(Invitation.parse(scan(KEY.uppercase())))
        assertNull(Invitation.parse(KEY))
    }

    private fun scan(text: String): String {
        val size = 960
        val code = QRCodeWriter().encode(
            text, BarcodeFormat.QR_CODE, size, size,
            mapOf(EncodeHintType.ERROR_CORRECTION to ErrorCorrectionLevel.M),
        )
        val image = ByteArray(size * size) { i ->
            if (code[i % size, i / size]) 0 else -1
        }
        return checkNotNull(decodeQr(image, size, size, size))
    }

    private val rooms = "ABCDEFGHIJKLMNOPQRSTUVWXYZ ZYXWVUTSRQPONMLKJIHGFEDCBA"
    private val challenge = "AAAAAAAAAAAAAAAAAAAAAAAAAA"
    private val body = "ONE.EXAMPLE:9009 $rooms $challenge"
    private val valid = "QROC-SESSION1 PUBLIC $body - " + KEY.uppercase()

    @Test
    fun readsPublicAndPrivateSessions() {
        val invite = checkNotNull(Invitation.parse(scan(valid)))
        assertEquals(valid, invite.text)
        assertFalse(invite.privateRelay)
        assertFalse(invite.download)
        val download = valid.replace("SESSION1", "FILES1").replace(challenge, "A".repeat(52))
        assertTrue(checkNotNull(Invitation.parse(scan(download))).download)
        val relay = Relay("one.example", 9009)
        assertNull(invite.relay.listedIn(listOf(relay.copy(port = 9008))))
        assertEquals(relay, invite.relay.listedIn(listOf(relay)))
        val custom = "QROC-SESSION1 PRIVATE $body 5020C3A421 " + KEY.uppercase()
        val other = checkNotNull(Invitation.parse(scan(custom)))
        assertTrue(other.privateRelay)
        assertEquals(custom, other.text)
        val ipv6 = custom.replace("ONE.EXAMPLE:9009", "[2001:DB8::1]:1234").replace("5020C3A421", "-")
        assertEquals("[2001:DB8::1]:1234", Invitation.parse(ipv6)?.relay.toString())
        assertEquals(ipv6, Invitation.parse(ipv6)?.text)
    }

    // The sample invitation has 2080 ASCII bytes. The tag is the first
    // 16 bytes of its SHA-256 digest, as the receiver writes them.
    private val tag = "5911C073136FFA9A100A691D086CFE78"

    private fun frame(start: Int, end: Int) =
        "QF1 $tag " + start.toString().padStart(4, '0') + "/2080 " + valid.substring(start, end)

    @Test
    fun collectsFramesAcrossLoopsAndResizes() {
        val reader = InvitationReader()
        val tail = scan(frame(1040, valid.length))
        assertNull(reader.read(tail))
        assertEquals(50, reader.progress)
        assertNull(reader.read(tail))
        assertEquals(50, reader.progress)
        assertNull(reader.read(scan(frame(0, 720))))
        assertEquals(valid, reader.read(scan(frame(640, 1111)))?.text)
        assertNull(reader.progress)
    }

    @Test
    fun separatesInvitationsAndChecksContents() {
        val reader = InvitationReader()
        val first = frame(0, 1040)
        val last = frame(1040, valid.length)
        assertNull(reader.read(first.replace(tag, "A".repeat(32))))
        assertNull(reader.read(last))
        assertEquals(50, reader.progress)
        assertNull(reader.read(first.replace("ONE.EXAMPLE", "TWO.EXAMPLE")))
        assertNull(reader.progress)
        assertNull(reader.read(first))
        assertNull(reader.read(first.replace("ONE.EXAMPLE", "TWO.EXAMPLE")))
        assertNull(reader.progress)
        assertNull(reader.read(last))
        reader.clear()
        assertNull(reader.read(first))
        assertEquals(valid, reader.read(valid)?.text)
        assertNull(reader.progress)
    }

    @Test
    fun recognizesOtherVersions() {
        val reader = InvitationReader()
        // The rest of the code can look different in another version.
        for (text in listOf(valid, valid.replace("SESSION1", "FILES1"), "QROC-SESSION1 X", "QROC-FILES1 ")) {
            for (version in listOf(0, 2, 9999)) {
                val other = text.replaceFirst("1 ", "$version ")
                assertNull(reader.read(other))
                assertEquals(version, reader.otherVersion)
                val digest = MessageDigest.getInstance("SHA-256").digest(other.toByteArray())
                val header = "QF1 " + digest.take(16).joinToString("") { "%02X".format(it) }
                val half = other.length / 2
                assertNull(reader.read("$header %04d/%04d ".format(0, other.length) + other.take(half)))
                assertNull(reader.otherVersion)
                assertNull(reader.read("$header %04d/%04d ".format(half, other.length) + other.drop(half)))
                assertEquals(version, reader.otherVersion)
                assertNull(reader.progress)
            }
        }
        assertNull(reader.read(frame(0, 1040)))
        for (text in listOf(
            "QROC-SESSION2", "QROC-SESSION02 X", "QROC-SESSION-1 X", "QROC-SESSION X", "QROC-SESSION10000 X",
            "QROC-PAIR2 X", " QROC-SESSION2 X", "x\nQROC-SESSION2 X", "QROC1:23", "QROC-SESSION1 X",
        )) {
            assertNull(text, reader.read(text))
            assertNull(text, reader.otherVersion)
            assertEquals(50, reader.progress)
        }
        assertEquals(valid, reader.read(valid)?.text)
        assertNull(reader.otherVersion)
    }

    @Test
    fun rejectsMalformedFrames() {
        val reader = InvitationReader()
        for (frame in listOf(
            "QF1 $tag 0000/9999 A", "QF1 $tag 0000/0000 A", "QF1 $tag 2079/2080 AB",
            "QF1 $tag 0000/2080 ", "QF1 $tag 0000/2080 ä", "QF1 $tag -001/2080 A",
            "QF1 INVALID 0000/2080 A",
        )) {
            assertNull(reader.read(frame))
            assertNull(reader.progress)
        }
    }

    @Test
    fun rejectsInvalidInvitations() {
        for (text in listOf(
            valid.replace("SESSION1", "PAIR2"), valid.replace("PUBLIC", "UNKNOWN"),
            valid.replace("9009", "0"), valid.replace("9009", "09009"),
            valid.replace("ONE.", "user@"), valid.replace(":9009", ""),
            valid.replace("ABC", ""), valid.replace("ABC", "123"), valid.dropLast(1),
            valid.replace("ZYXW", "ABCD"), valid.replace(challenge, "A"),
            valid.replace(" - ", " 5057 "), valid.replace(" - ", " C0 ").replace("PUBLIC", "PRIVATE"),
            "$valid extra", " $valid", valid.replace("PUBLIC ", "PUBLIC  "),
        )) assertNull(Invitation.parse(text))
    }

    @Test
    fun readsVerificationCodeUnchanged() {
        val text = "QROC1:646667431862219233672320497364239266607141037911778342889334:$challenge"
        assertEquals(text, scan(text))
        assertNull(Invitation.parse(text))
    }

    @Test
    fun keepsOneHelperAndCountsOnlyCompletedScans() {
        val helper = FakeHelper()
        var starts = 0
        val session = Session(checkNotNull(Invitation.parse(valid))) {
            starts++
            helper
        }
        assertEquals("introduced", session.exchange("a"))
        assertFalse(session.confirmed)
        assertEquals("timeout", session.exchange("b"))
        assertFalse(session.confirmed)
        assertEquals("confirmed", session.exchange("b"))
        session.confirm()
        assertTrue(session.confirmed)
        assertEquals(0L, session.transfersSent)
        assertEquals("sent", session.exchange("c"))
        session.sent(Sent.Payload("c".toByteArray(), typed = false))
        assertEquals(1L, session.transfersSent)
        assertNull(session.exchange("d"))
        assertEquals("a\nb\nb\nc\nd\n", helper.requests.toString("UTF-8"))
        assertEquals(1, starts)
        session.close()
        assertTrue(helper.inputClosed.await(2, TimeUnit.SECONDS))
        assertFalse(helper.destroyed)
        assertNull(session.exchange("e"))
    }

    @Test
    fun checksDocumentsBeforeSending() {
        for (name in listOf("نامه\u200cها.txt", "👩\u200d💻.txt", "a".repeat(255))) {
            assertTrue(name, Document(name, -1).valid())
        }
        for (name in listOf(
            ".", "..", "  ", "../x", "a\\b", "a\nb", "\u200d", "\u200c ",
            "a\u200b.txt", "a\u202e.txt", "\ud800", "å".repeat(128),
        )) {
            assertFalse(name, Document(name, 0).valid())
        }
        assertFalse(Document("file", -2).valid())
    }

    @Test
    fun keepsCompletedTransfersOnlyForTheirSession() {
        val session = Session(checkNotNull(Invitation.parse(valid))) { error("helper started") }
        session.confirm()
        assertTrue(session.history.isEmpty())

        val original = byteArrayOf(0, -1, 42)
        val scan = Sent.Payload(original, typed = false)
        session.sent(scan)
        original.fill(0)
        val text = Sent.Payload("å".toByteArray(), typed = true)
        session.sent(text)
        val batch = Sent.Files(listOf(Document("empty", 0), Document("photo", 3500)))
        session.sent(batch)

        assertEquals(3L, session.transfersSent)
        assertEquals(listOf(batch, text, scan), session.history)
        assertArrayEquals(byteArrayOf(0, -1, 42), scan.bytes)
        assertEquals(2, text.bytes.size)
        session.close()
        assertTrue(session.history.isEmpty())
        assertArrayEquals(ByteArray(3), scan.bytes)
        assertArrayEquals(ByteArray(2), text.bytes)
    }

    @Test
    fun limitsHistoryWithoutResettingTheTransferCount() {
        val session = Session(checkNotNull(Invitation.parse(valid))) { error("helper started") }
        session.confirm()
        val first = Sent.Payload(byteArrayOf(42), typed = false)
        session.sent(first)
        repeat(100) { session.sent(Sent.Payload(byteArrayOf(it.toByte()), typed = false)) }
        assertEquals(101L, session.transfersSent)
        assertEquals(100, session.history.size)
        assertArrayEquals(byteArrayOf(0), first.bytes)
        assertArrayEquals(byteArrayOf(99), (session.history.first() as Sent.Payload).bytes)
        session.close()
    }

    @Test
    fun closingDuringLookupPreventsStartingTheHelper() {
        val session = Session(checkNotNull(Invitation.parse(valid))) { error("helper started") }
        session.close()
        assertNull(session.exchange("a"))
    }

    @Test
    fun distinguishesRepeatedFilenames() {
        val files = listOf("a", "A", "2-a", "a").map { Document(it, 0) }.distinctNames()
        assertEquals(4, files.map { it.name.lowercase() }.toSet().size)
    }

    @Test
    fun keepsTheExtensionOfLongRepeatedFilenames() {
        for ((name, short) in listOf(
            "a".repeat(251) + ".jpg" to "a".repeat(249) + ".jpg",
            "abc" + "😀".repeat(62) + ".jpg" to "abc" + "😀".repeat(61) + ".jpg",
            "å".repeat(127) + "a" to "å".repeat(126),
            // These extensions leave no room for the rest of the name.
            "a." + "b".repeat(253) to "file",
            "." + "b".repeat(254) to "file",
        )) {
            assertEquals(255, name.toByteArray().size)
            val files = List(3) { Document(name, 0) }.distinctNames()
            assertEquals(listOf(name, "2-$short", "3-$short"), files.map { it.name })
            assertTrue(files.all { it.valid() })
        }
    }

    @Test
    fun usesTheNamesThatAndroidCanSave() {
        val long = "x".repeat(247)
        for ((names, want) in listOf(
            listOf("a \"*:<>?|.txt") to listOf("a _______.txt"),
            listOf("12:30.txt", "12_30.txt") to listOf("12_30.txt", "2-12_30.txt"),
            listOf("$long:abc.txt", "${long}_abc.txt") to
                listOf("${long}_abc.txt", "2-${long}_a.txt"),
        )) {
            val files = names.map { Document(it, 0) }.distinctNames()
            assertEquals(want, files.map { it.name })
            assertTrue(files.all { it.valid() })
        }
    }

    @Test
    fun keepsOfferedNamesThatStorageDoesNotKnow() {
        val offered = listOf("one", "two", "three").map { Document(it, 3) }
        val names = offered.savedNames {
            when (it.name) {
                "one" -> throw IOException("Missing document")
                "two" -> throw SecurityException()
                else -> "three (1)"
            }
        }
        assertEquals(
            listOf(
                Document("one", 3, found = false),
                Document("two", 3, found = false),
                Document("three (1)", 3),
            ),
            names,
        )
    }

    @Test
    fun noticesWhenAnIdleComputerLeaves() {
        for (status in listOf(3, 4)) {
            val session = Session(checkNotNull(Invitation.parse(valid))) { FakeHelper(status) }
            session.exchange("a")
            session.confirm()
            val notified = CountDownLatch(1)
            session.watch { lost ->
                if (lost == (status == 4)) notified.countDown()
            }
            assertTrue(notified.await(2, TimeUnit.SECONDS))
            session.close()
        }
    }

    @Test
    fun everyExchangeIsProgress() {
        var seconds = 0L
        val session = Session(
            checkNotNull(Invitation.parse(valid)), { TimeUnit.SECONDS.toNanos(seconds) },
        ) {
            FakeHelper { seconds += 40 }
        }
        // The phone and the computer each need 40 seconds for a file. The
        // whole batch takes much longer than a minute.
        repeat(4) {
            seconds += 40
            assertEquals(40_000L, session.idleMs)
            session.exchange("saved")
            assertEquals(0L, session.idleMs)
        }
        assertEquals(320L, seconds)
        seconds += 60
        assertEquals(60_000L, session.idleMs)
        session.close()
    }

    @Test
    fun readingAFileAgainIsProgress() {
        var seconds = 0L
        val session = Session(
            checkNotNull(Invitation.parse(valid)), { TimeUnit.SECONDS.toNanos(seconds) },
        ) { FakeHelper() }
        seconds = 40
        session.progress()
        seconds += 40
        assertEquals(40_000L, session.idleMs)
        session.close()
    }

    @Test
    fun findsFilesThatChangedWhileSending() {
        val sent = ByteArray(600_000) { it.toByte() }
        val sum = MessageDigest.getInstance("SHA-256").digest(sent)
        val edited = sent.copyOf().apply { this[size - 1]++ }
        var read = 0L
        fun matches(bytes: ByteArray) =
            bytes.inputStream().matches(sent.size.toLong(), sum) { read = it }
        assertTrue(matches(sent))
        assertEquals(sent.size.toLong(), read)
        for (changed in listOf(edited, sent + 0, sent.copyOf(sent.size - 1), byteArrayOf())) {
            assertFalse(matches(changed))
        }
        // A provider may never stop.
        val endless = object : InputStream() {
            override fun read() = 0
        }
        assertFalse(endless.matches(0, sum) {})
    }

    @Test
    fun aRequestIsProgressBeforeTheReply() {
        var seconds = 0L
        var idle = -1L
        lateinit var session: Session
        session = Session(
            checkNotNull(Invitation.parse(valid)), { TimeUnit.SECONDS.toNanos(seconds) },
        ) {
            FakeHelper { idle = session.idleMs }
        }
        seconds = 40
        session.exchange("saved")
        assertEquals(0L, idle)
        session.close()
    }

    private class FakeHelper(
        private val status: Int = 0,
        private val onRequest: () -> Unit = {},
    ) : Process() {
        val inputClosed = CountDownLatch(1)
        val requests = object : ByteArrayOutputStream() {
            override fun flush() = onRequest()

            override fun close() {
                super.close()
                inputClosed.countDown()
            }
        }
        private val replies = "introduced\ntimeout\nconfirmed\nsent\n".byteInputStream()
        var destroyed = false

        override fun getOutputStream() = requests
        override fun getInputStream() = replies
        override fun getErrorStream() = "".byteInputStream()
        override fun waitFor() = status
        override fun exitValue() = status
        override fun destroy() {
            destroyed = true
        }
    }

    @Test
    fun rejectsMixedCaseAndOtherCodes() {
        val invalid = listOf(
            KEY.replaceFirst("age", "AGE"), KEY.uppercase().replaceFirst("AGE", "age"),
            KEY.replaceFirst("k", "K"), KEY.dropLast(1) + "q", " $KEY", "\"$KEY\"",
            "{}", "AGE-SECRET-KEY-1...",
        )
        for (text in invalid) assertNull(canonicalRecipientKey(text))
    }

    @Test
    fun rejectsAnythingElse() {
        val invalid = listOf(
            "", "age1pq1", KEY.dropLast(1), KEY + "q", KEY.replaceFirst("age", "agf"), " $KEY",
            KEY.uppercase(), KEY.take(1000) + "b" + KEY.drop(1001),
            // Two neighbours have changed places.
            KEY.take(100) + KEY[101] + KEY[100] + KEY.drop(102),
            "age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p",
        )
        check(KEY[100] != KEY[101])
        for (key in invalid) assertFalse(key, isPublicKey(key))
    }
}

private val KEY = """
    age1pq17lmk6cegdawkqtlhp0r2pymuvhsuvtrkh4k9jgcqngu6k4rl793f02dyelmx8r4lap8a2xpqc7q345kszmf
    jt38k0jmhms6l2py36usswq3nrsl4mg298krcnrzz98cte7pajc9muzept59uw37vrp5nsyqpwxawjrxlc7cahw9m4
    05sk9qu2pekxa9cj9n6fr49efqg8kujxvy9537rn6xyuxm80d3pxr6zv7pca3pg6zdetre6xfc5dvjwh0zl3q535e2
    f54q5mreq0rxsgfnsgc4aejmqfddf6t5pvzrenxzzxut8dkcju8en5dxtj67m93aj5fyxjq5g0dx8kzrr2fcfye4fs
    u3rnqsmjfvfxgtv35h5dssjyzsu8ffye0ssmrrqg8xu5xuf7v5xwmxvtp2p5hz4vutjcx8rw740az4jwwc5u2ktzuu
    jjqfrzuf6vfdzc2pxepc2g27pqe5egxqa2v70nvzvwutthgvjs7nwds3duj5apv596kdm2rs95hls3zf9tq9u9ccn0
    gty070xnrysef0eycnmpys9ux788np0gfrs8q4vhk99et2z2x96euy5kylw3jllkc2uu6fh0ythkmncffnr4v986wv
    4ylcmjxhjv8z4cwtcjw2l7fmrnu2fen8ny5v8fj56pyt9szqeewske09t3q688vdqgpsvvh9sgvvy0jhycc05njw5v
    w0swcy23cmxkxpkkugh404r6fh7j9tczcdqke7yq9vr48v5ja2xneprvxenef7tpdcww2m7asx6h9tach5k4sp9cgg
    e3jmnkktqkcmvh766fr7gs0kh4zm9yu44scvdsens65d283s2qanwysfuu75aacsgwn9p0n40rrq0jgmk55j4pxw2q
    68hz297sa20scff38xdgzznreuvh3u20fspz5jvs64dxq9h9m0rcr4hnrd9l2wn0zuwcvdzwhwy05h74dr7j62ml5w
    rlg3j4luyyy2rk4sqd2lag3qxmgxq4lpktgwrjl93vyyahkc52lpg38m8rtgky6eruezseqcqh32txhcf9xtajcy7z
    cxrggfm9je50r0cnxvledhpnxaafed6525epk9qvfdr3ya7td0rezj970s4q7qrvedge9msgzed0xr5alcqjhauk03
    xjs739s5yld7wtgtyyrfgn49cenyv4x290v5vfva6wl0r4etf80ac7kdea3ck4xesrwpsrf67yxlc097gyxpjmdch6
    4vkr46sedkc4jp8sgv0533zlehnf9ak8n9vfs8e9yanc4cm2ngj2sl7x2mhfqx3twte00efxgxh455t8j2vy5vljw4
    fdhnj85vyve7h9npdsuzf2z3kpdds3mar0xlaq9ac9nzympff3saunchpngsrqc276k973vvx4kukc8cy0a44n2l4x
    cxqtfzrrekqkl8stpydwnnvhwxcdsgcq8jn90ev4ya70rzp536g5j23c8cfkea32nfxgkjt3fzy0qeljkm9zza2qpj
    dsl0jqagkru64cxt6272xymd7pgn2wjeuqe3fwuy828cusefuvvyj3gg3mkdcnzdrwnakf4kynw87gq0xe47gzn6t3
    g7nstdtpznv2289f978wkfvx6e8nnyxtwc8ad23jjspk89ejaqmv29zqfc8cpasqntcv2gqm3trfw3ac464lq4svz5
    mt6jk6mq94rmujlh3h3ysdvc9a6rvfn6t3erfcgdqrx82ax99mlzxxkn2tum8cqyuuvw4xqtt30suztc3jn68ydu44
    t84grpyz8mxthzzg3gj5tuj4fumvqt2fjajvvh488rqns4p8rpmkhy0fq5y8skxgnl20z6f7u8feqqdkkr0vyt9wua
    p085sysl83wrj9f2kuj7m0ztj9ylpl4zm8thljgsa4pfxk03tkj5dkzt9jd44fql237c7
""".filterNot(Char::isWhitespace)
