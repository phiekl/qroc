// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package se.pxy.qroc

import android.Manifest.permission.ACCESS_LOCAL_NETWORK
import android.content.Context
import android.content.pm.PackageManager.PERMISSION_GRANTED
import android.net.Uri
import android.os.Build.VERSION.SDK_INT
import android.os.Build.VERSION_CODES.CINNAMON_BUN
import android.os.SystemClock
import android.util.Base64
import java.io.File
import java.io.IOException
import java.io.InputStream
import java.net.InetAddress
import java.net.UnknownHostException
import java.security.MessageDigest
import kotlin.concurrent.thread
import org.json.JSONArray
import org.json.JSONException
import org.json.JSONObject

/** The first transfer starts the helper after checking the relay. */
fun newSession(context: Context, invite: Invitation): Session {
    val path = File(context.applicationInfo.nativeLibraryDir, "libsender.so").path
    return Session(invite) {
        ProcessBuilder(path).redirectError(File("/dev/null")).start()
    }
}

/** Android resolves the relay and checks local network permissions for each transfer. */
class Transfer(
    private val context: Context,
    private val session: Session,
    private val message: Message,
    private val onLocalNetwork: () -> Unit,
    private val onSent: (folder: String, files: List<Document>) -> Unit,
    private val onOffer: (List<Document>) -> Unit,
    private val onText: (String) -> Unit,
    private val onProgress: (String) -> Unit,
    private val onUnsent: (String) -> Unit,
    private val onError: (String) -> Unit,
) {
    val filesInProgress get() = message is Message.Upload || message == Message.Download

    // The main thread can end the transfer while the worker reads the next file.
    @Volatile
    var uploaded: List<Document> = emptyList()
        private set

    fun start() = worker { send() }

    fun decline(done: () -> Unit) = worker {
        // Wait for the helper to send the decline before ending the session.
        session.exchange(JSONObject().put("ok", false).toString())
        post(done)
    }

    fun accept(tree: Uri, offer: List<Document>) = worker {
        val destination = Destination(context.contentResolver, tree)
        var event = acknowledge()
        val saved = offer.mapIndexed { index, file ->
            var total = 0L
            val uri = destination.save(file.name) { output ->
                while (!event.optBoolean("end")) {
                    val bytes = Base64.decode(event.getString("chunk"), Base64.NO_WRAP)
                    output.write(bytes)
                    total += bytes.size
                    progress(index, offer, total)
                    event = acknowledge()
                }
                checkActive()
            }
            event = acknowledge()
            Document(file.name, total, uri)
        }
        if (!event.optBoolean("sent")) throw IOException(context.getString(R.string.helper_ended))
        post { onSent(destination.folder, saved) }
    }

    private fun worker(action: () -> Unit) {
        thread(name = "transfer") {
            try {
                action()
            } catch (_: LocalNetworkException) {
                post(onLocalNetwork)
            } catch (e: UnsentException) {
                post { onUnsent(e.message.orEmpty()) }
            } catch (e: IOException) {
                post { onError(e.message.orEmpty()) }
            } catch (_: JSONException) {
                post { onError(context.getString(R.string.helper_ended)) }
            } catch (_: InterruptedException) {
                post { onError(context.getString(R.string.helper_ended)) }
            } catch (_: RuntimeException) {
                post { onError(context.getString(R.string.file_error)) }
            }
        }
    }

    private fun send() {
        val relay = if (session.privateRelay) session.relay else {
            val relays = try {
                PublicRelays.load(context)
            } catch (e: IOException) {
                throw UnsentException(e.message)
            }
            session.relay.listedIn(relays) ?: throw IOException(context.getString(R.string.relay_unlisted))
        }
        if (session.privateRelay && relay.host.endsWith(".local", true) && lacksLocalNetwork()) {
            throw LocalNetworkException()
        }
        val addresses = try {
            InetAddress.getAllByName(relay.host).filter { session.privateRelay || isPublic(it) }
                .ifEmpty { throw UnknownHostException(relay.host) }
        } catch (_: UnknownHostException) {
            throw UnsentException(context.getString(R.string.relay_not_found, relay.host))
        } catch (_: SecurityException) {
            // On GrapheneOS the user can turn off the network for an app.
            throw UnsentException(context.getString(R.string.no_network))
        }

        val request = JSONObject()
            .put("relays", JSONArray(relay.endpoints(addresses)))
        when (message) {
            is Message.Pairing -> request.put("invitation", message.text)
            is Message.Verification -> request.put("verification", message.text)
            is Message.Scan -> request.put("data", message.encoded)
            is Message.Upload -> request.put("upload", JSONArray().apply {
                for (file in message.files) put(file.metadata())
            })
            Message.Download -> request.put("download", true)
        }
        var event = exchange(request, initial = true)
        if (message is Message.Upload && event.has("read")) event = upload(message.files, event)
        if (message == Message.Download && event.has("text")) {
            val received = event.getString("text")
            if (!acknowledge().optBoolean("sent")) throw IOException(context.getString(R.string.helper_ended))
            post { onText(received) }
            return
        }
        if (message == Message.Download && event.has("files")) {
            val offer = Document.offered(event.getJSONArray("files"))
            post { onOffer(offer) }
            return
        }
        when {
            event.optBoolean("sent") -> post { onSent("", uploaded) }
            event.optBoolean("mismatch") -> throw IOException(context.getString(R.string.verification_mismatch))
            event.optBoolean("relay_failed") && event.optBoolean("timed_out") &&
                (!filesInProgress || event.optBoolean("unsent")) &&
                session.privateRelay && addresses.any(::isLocal) && lacksLocalNetwork() ->
                throw LocalNetworkException()
            event.optBoolean("unsent") -> throw UnsentException(event.optString("error"))
            else -> throw IOException(event.optString("error", context.getString(R.string.helper_ended)))
        }
    }

    private fun upload(files: List<Document>, first: JSONObject): JSONObject {
        var event = first
        val buffer = ByteArray(256 * 1024)
        for ((index, file) in files.withIndex()) {
            val sum = MessageDigest.getInstance("SHA-256")
            var total = 0L
            open(file).use {
                while (true) {
                    checkActive()
                    val limit = event.getInt("read")
                    val n = it.read(buffer, 0, minOf(buffer.size, limit))
                    if (n < 0) break
                    val chunk = Base64.encodeToString(buffer, 0, n, Base64.NO_WRAP)
                    event = sendBlock(JSONObject().put("chunk", chunk), index, files)
                    sum.update(buffer, 0, n)
                    total += n
                }
            }
            // The computer keeps the file only after the end below. Another
            // app may have written to it, and the blocks would then be a
            // mixture of two versions.
            val unchanged = open(file).use { input ->
                input.matches(total, sum.digest()) { bytes ->
                    checkActive()
                    session.progress()
                    progress(index, files, bytes, R.string.file_check)
                }
            }
            if (!unchanged) throw IOException(context.getString(R.string.file_changed, escape(file.name)))
            event = sendBlock(JSONObject().put("end", true), index, files)
            // The helper waits for the file receipt before requesting the
            // next file or reporting success. Block progress alone is not enough.
            val confirmed = if (index == files.lastIndex) {
                event.optBoolean("sent")
            } else {
                event.optInt("read") > 0
            }
            if (!confirmed) throw IOException(context.getString(R.string.helper_ended))
            uploaded = uploaded + Document(file.name, total)
        }
        return event
    }

    private fun open(file: Document) =
        context.contentResolver.openInputStream(checkNotNull(file.uri))
            ?: throw IOException(context.getString(R.string.file_error))

    private fun sendBlock(request: JSONObject, index: Int, files: List<Document>): JSONObject {
        var event = exchange(request)
        while (event.has("written")) {
            progress(index, files, event.getLong("written"))
            event = acknowledge()
        }
        return event
    }

    private var lastUpdate = 0L

    private fun progress(
        index: Int, batch: List<Document>, bytes: Long, text: Int = R.string.file_progress,
    ) {
        val now = SystemClock.elapsedRealtime()
        val file = batch[index]
        val last = bytes == file.size && text == R.string.file_progress
        if (now - lastUpdate < 250 && !last) return
        lastUpdate = now
        val status = context.getString(
            text, index + 1, batch.size, escape(file.name),
            context.fileSize(bytes), context.fileSize(file.size),
        )
        post { onProgress(status) }
    }

    private fun checkActive() {
        if (session.closed) throw IOException(context.getString(R.string.ended))
    }

    private fun acknowledge() = exchange(JSONObject().put("ok", true))

    private fun exchange(request: JSONObject, initial: Boolean = false): JSONObject {
        val reply = session.exchange(request.toString())
            ?: throw IOException(context.getString(R.string.helper_ended))
        val event = JSONObject(reply)
        if (!initial && event.has("error")) {
            throw IOException(event.getString("error"))
        }
        return event
    }

    private fun lacksLocalNetwork() = SDK_INT >= CINNAMON_BUN &&
        context.checkSelfPermission(ACCESS_LOCAL_NETWORK) != PERMISSION_GRANTED

    private fun post(callback: () -> Unit) = context.mainExecutor.execute {
        if (!session.closed) callback()
    }
}

/** Tells if this stream has the bytes with that SHA-256 checksum and nothing else. */
internal fun InputStream.matches(size: Long, sum: ByteArray, onRead: (Long) -> Unit): Boolean {
    val actual = MessageDigest.getInstance("SHA-256")
    val buffer = ByteArray(256 * 1024)
    var total = 0L
    while (total <= size) {
        val n = read(buffer)
        if (n < 0) return actual.digest().contentEquals(sum)
        actual.update(buffer, 0, n)
        total += n
        onRead(total)
    }
    return false
}

private class LocalNetworkException : IOException()

/** The phone did not enter the room and can try again. */
private class UnsentException(message: String?) : IOException(message)
