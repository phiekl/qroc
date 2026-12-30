// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package se.pxy.qroc

import android.Manifest.permission.ACCESS_LOCAL_NETWORK
import android.Manifest.permission.CAMERA
import android.app.Dialog
import android.content.ClipData
import android.content.ClipDescription
import android.content.ClipboardManager
import android.content.Intent
import android.content.pm.PackageManager.PERMISSION_GRANTED
import android.net.Uri
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.os.PersistableBundle
import android.os.SystemClock
import android.text.SpannableStringBuilder
import android.text.Spanned.SPAN_EXCLUSIVE_EXCLUSIVE
import android.text.style.ForegroundColorSpan
import android.view.Gravity
import android.view.View
import android.view.ViewTreeObserver
import android.view.ViewGroup.LayoutParams.MATCH_PARENT
import android.view.ViewGroup.LayoutParams.WRAP_CONTENT
import android.view.Window
import android.view.WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON
import android.view.WindowManager.LayoutParams.FLAG_SECURE
import android.view.inputmethod.InputMethodManager
import android.widget.Button
import android.widget.EditText
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import androidx.activity.ComponentActivity
import androidx.activity.addCallback
import androidx.activity.result.contract.ActivityResultContracts.OpenDocumentTree
import androidx.activity.result.contract.ActivityResultContracts.OpenMultipleDocuments
import androidx.activity.result.contract.ActivityResultContracts.RequestPermission
import kotlin.concurrent.thread

private enum class Screen(val title: Int, val icon: Int = 0) {
    ACCESS(R.string.camera_title),
    UNAVAILABLE(R.string.camera_failed),
    PAIR(R.string.pair_title),
    VERIFY(R.string.verify_title),
    ACTIONS(R.string.actions_title),
    EDIT(R.string.send_text),
    FILES(R.string.scanned_title),
    OFFER(R.string.incoming),
    RETRY_DOWNLOAD(R.string.incoming_transfer),
    SAVED(R.string.saved, R.drawable.done),
    RECEIVED(R.string.received_text, R.drawable.done),
    SCAN(R.string.scan_title),
    REVIEW(R.string.scanned_title),
    CONNECTING(R.string.starting_title, R.drawable.lock),
    SENT(R.string.sent_title, R.drawable.done),
    HISTORY(R.string.history),
    ENDED(R.string.ended_title, R.drawable.key);

    val scanning: Boolean
        get() = this == PAIR || this == VERIFY || this == SCAN
}

private const val BACKGROUND_MS = 120_000L
private const val TRANSFER_MS = 60_000L
private const val MAX_COLORED = 1000

/** One activity holds one pairing until the user ends it or leaves the app. */
class MainActivity : ComponentActivity() {
    private lateinit var scanner: Scanner
    private val reader = InvitationReader()
    private var screen = Screen.PAIR
    private var session: Session? = null
    private var transfer: Transfer? = null
    private var afterLocalNetwork: ((granted: Boolean) -> Unit)? = null
    private var dialog: Dialog? = null
    private val timer = Handler(Looper.getMainLooper())
    private var background = false
    private var stoppedAt: Long? = null
    private val expire = Runnable { end(getString(R.string.expired)) }
    private val timeout = Runnable { checkProgress() }

    private val scroll get() = requireViewById<View>(R.id.scroll)
    private val editor get() = requireViewById<EditText>(R.id.editor)
    private var historyScrollY = 0
    private var editing = false
    private var reviewed = byteArrayOf()
    private var lookup: Any? = null
    private var incoming = emptyList<Document>()
    private var waitingForFolder: Transfer? = null

    private val pickFiles = registerForActivityResult(OpenMultipleDocuments()) { uris ->
        if (screen == Screen.ACTIONS && uris.isNotEmpty()) select(uris)
    }
    private val pickFolder = registerForActivityResult(OpenDocumentTree()) { tree ->
        val pending = waitingForFolder
        if (pending != null && pending === transfer && screen == Screen.OFFER && tree != null) {
            connecting(R.string.receiving)
            pending.accept(tree, incoming)
        }
    }

    private val camera = registerForActivityResult(RequestPermission()) { allowed ->
        if (allowed && screen == Screen.ACCESS) pair()
    }
    private val localNetwork = registerForActivityResult(RequestPermission()) { granted ->
        val next = afterLocalNetwork
        afterLocalNetwork = null
        next?.invoke(granted)
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        window.addFlags(FLAG_SECURE)
        setContentView(R.layout.main)
        findViewById<View>(R.id.root).isSaveFromParentEnabled = false
        scanner = Scanner(
            activity = this,
            preview = findViewById(R.id.preview),
            flash = findViewById(R.id.flash),
            onText = ::checkScan,
            onError = {
                reset()
                show(Screen.UNAVAILABLE, it.message.orEmpty(), R.string.try_again to ::pair)
            },
        )
        findViewById<Button>(R.id.navigation).apply {
            setText(R.string.menu)
            setOnClickListener { menu() }
        }
        findViewById<Button>(R.id.scan_qr).setOnClickListener { scan() }
        findViewById<Button>(R.id.send_files).setOnClickListener { pickFiles.launch(arrayOf("*/*")) }
        findViewById<Button>(R.id.send_text).setOnClickListener { edit() }
        onBackPressedDispatcher.addCallback(this) {
            when (screen) {
                Screen.REVIEW -> if (editing) edit() else scan()
                Screen.EDIT, Screen.FILES, Screen.SCAN, Screen.SENT -> actions()
                Screen.HISTORY -> returnToHistory()
                Screen.OFFER -> decline()
                Screen.RETRY_DOWNLOAD -> end(getString(R.string.ended))
                Screen.CONNECTING -> confirmCancel()
                else -> {
                    reset()
                    finishAndRemoveTask()
                }
            }
        }
        pair()
        if (screen == Screen.ACCESS) camera.launch(CAMERA)
    }

    override fun onStart() {
        super.onStart()
        scanner.stayAwake()
        background = false
        timer.removeCallbacks(expire)
        val since = stoppedAt
        stoppedAt = null
        if (since != null && SystemClock.elapsedRealtime() - since >= BACKGROUND_MS) {
            end(getString(R.string.expired))
        }
        if (screen == Screen.ACCESS && checkSelfPermission(CAMERA) == PERMISSION_GRANTED) pair()
    }

    override fun onStop() {
        if (reader.progress != null) {
            reader.clear()
            findViewById<TextView>(R.id.scan_status).setText(R.string.scan_pair)
        }
        background = true
        updateExpiry()
        super.onStop()
    }

    // Give an idle session two minutes after a background transfer finishes.
    private fun updateExpiry() {
        val busy = screen == Screen.CONNECTING && transfer?.filesInProgress == true
        if (!background || (session == null && screen != Screen.RECEIVED) || busy) {
            timer.removeCallbacks(expire)
            stoppedAt = null
        } else if (stoppedAt == null) {
            stoppedAt = SystemClock.elapsedRealtime()
            timer.postDelayed(expire, BACKGROUND_MS)
        }
    }

    override fun onDestroy() {
        reset()
        scanner.close()
        super.onDestroy()
    }

    private fun reset() {
        reader.clear()
        scanner.stop()
        timer.removeCallbacksAndMessages(null)
        stoppedAt = null
        afterLocalNetwork = null
        dialog?.setOnDismissListener(null)
        dialog?.dismiss()
        dialog = null
        transfer = null
        waitingForFolder = null
        clearSelection()
        findViewById<LinearLayout>(R.id.history_rows).removeAllViews()
        session?.close()
        session = null
    }

    private fun end(message: String) {
        val confirmed = transfer?.uploaded.orEmpty()
        val partial = if (confirmed.isEmpty()) null else Sent.Files(confirmed)
        reset()
        val text = if (partial == null) message else {
            message + "\n\n" + getString(R.string.partial_upload, summary(partial))
        }
        show(Screen.ENDED, text, R.string.new_session to ::pair, item = partial)
    }

    private fun sessionDialog(layout: Int): Dialog {
        val panel = Dialog(this)
        panel.requestWindowFeature(Window.FEATURE_NO_TITLE)
        panel.window?.apply {
            addFlags(FLAG_SECURE)
            setBackgroundDrawableResource(R.drawable.menu_surface)
        }
        panel.setContentView(layout)
        // Give the action rows a definite width even when the title is short.
        panel.window?.setLayout(MATCH_PARENT, WRAP_CONTENT)
        return panel
    }

    private fun confirmCancel() {
        val prompt = sessionDialog(R.layout.cancel)
        val (title, warning) = when {
            session?.confirmed != true -> R.string.cancel_pairing to R.string.pairing_warning
            transfer?.filesInProgress != true -> R.string.cancel_message to R.string.message_warning
            // The computer has not said yet if it sends text or files.
            session?.download == true && incoming.isEmpty() -> R.string.cancel_transfer to R.string.waiting_warning
            else -> R.string.cancel_transfer to R.string.cancel_warning
        }
        prompt.requireViewById<View>(R.id.cancel_pane).accessibilityPaneTitle = getText(title)
        prompt.requireViewById<TextView>(R.id.cancel_title).setText(title)
        prompt.requireViewById<TextView>(R.id.cancel_body).setText(warning)
        prompt.requireViewById<Button>(R.id.keep_transfer).setOnClickListener { prompt.dismiss() }
        prompt.requireViewById<Button>(R.id.end_session).setOnClickListener {
            end(getString(R.string.ended))
        }
        prompt.setOnDismissListener { if (dialog === prompt) dialog = null }
        dialog = prompt
        prompt.show()
    }

    private fun menu() {
        val active = session
        val menu = sessionDialog(R.layout.menu)
        menu.requireViewById<Button>(R.id.close_menu).setOnClickListener { menu.dismiss() }
        menu.requireViewById<Button>(R.id.open_licences).setOnClickListener {
            startActivity(Intent(this, LicencesActivity::class.java))
        }

        val state = when {
            active == null -> R.string.not_paired
            active.confirmed -> R.string.paired
            else -> R.string.verifying
        }
        menu.requireViewById<TextView>(R.id.session_state).setText(state)
        menu.requireViewById<View>(R.id.session_details).isVisible = active != null
        menu.requireViewById<View>(R.id.session_actions).isVisible = active != null
        if (active != null) {
            menu.requireViewById<TextView>(R.id.relay_kind).setText(
                if (active.privateRelay) R.string.private_relay else R.string.public_relay,
            )
            menu.requireViewById<TextView>(R.id.relay_address).text =
                active.relay.toString().lowercase()
            menu.requireViewById<TextView>(R.id.sent_count).apply {
                isVisible = active.confirmed && !active.download
                text = getString(R.string.scans_sent, active.transfersSent)
            }
            menu.requireViewById<Button>(R.id.end_session).setOnClickListener {
                end(getString(R.string.ended))
            }
        }

        // Pause the camera while the menu or licences cover the scanner.
        if (screen.scanning) scanner.stop()
        menu.setOnDismissListener {
            if (dialog === menu) {
                dialog = null
                if (screen.scanning) scanner.start()
            }
        }
        dialog = menu
        menu.show()
    }

    private fun pair() {
        reset()
        if (checkSelfPermission(CAMERA) != PERMISSION_GRANTED) {
            show(
                Screen.ACCESS, getString(R.string.camera_body),
                R.string.allow_camera to { camera.launch(CAMERA) },
            )
            return
        }
        show(Screen.PAIR)
        findViewById<TextView>(R.id.scan_status).setText(R.string.scan_pair)
        scanner.start()
    }

    private fun verify() {
        show(Screen.VERIFY)
        findViewById<TextView>(R.id.scan_status).setText(R.string.scan_verification)
        scanner.start()
    }

    private fun clearSelection() {
        reviewed.fill(0)
        reviewed = byteArrayOf()
        lookup = null
        incoming = emptyList()
        editing = false
        editor.text.clear()
    }

    private fun actions(message: String = "") {
        clearSelection()
        val active = session ?: return
        val rows = findViewById<LinearLayout>(R.id.history_rows)
        rows.removeAllViews()
        findViewById<View>(R.id.history).isVisible = active.history.isNotEmpty()
        active.history.forEachIndexed { index, item ->
            val number = active.transfersSent - index
            val caption = getString(R.string.history_item, number, summary(item))
            val row = Button(this).apply {
                text = caption
                gravity = Gravity.START or Gravity.CENTER_VERTICAL
                setCompoundDrawablesRelativeWithIntrinsicBounds(0, 0, R.drawable.prompt, 0)
                setOnClickListener {
                    historyScrollY = scroll.scrollY
                    show(
                        Screen.HISTORY, caption,
                        secondary = R.string.back to ::returnToHistory, item = item,
                    )
                }
            }
            rows.addView(row, MATCH_PARENT, WRAP_CONTENT)
        }
        show(Screen.ACTIONS, message)
    }

    private fun returnToHistory() {
        show(Screen.ACTIONS)
        // The list can be taller than the receipt. Restore its position
        // after Android measures the list again and before it draws.
        scroll.viewTreeObserver.addOnPreDrawListener(object : ViewTreeObserver.OnPreDrawListener {
            override fun onPreDraw(): Boolean {
                scroll.viewTreeObserver.removeOnPreDrawListener(this)
                if (screen == Screen.ACTIONS) scroll.scrollTo(0, historyScrollY)
                return true
            }
        })
    }

    private fun sent(active: Session, item: Sent) {
        active.sent(item)
        show(Screen.SENT, primary = R.string.next_scan to { actions() }, item = item)
    }

    /** A slow or failed lookup of the names must not hide that all files arrived. */
    private fun saved(folder: String, files: List<Document>) {
        fun summary(files: List<Document>) = folder + "\n\n" + describe(files)
        reset()
        show(Screen.SAVED, summary(files), R.string.new_session to ::pair)
        val current = Any()
        lookup = current
        thread(name = "documents") {
            val named = files.savedNames { Document.selected(contentResolver, checkNotNull(it.uri)).name }
            mainExecutor.execute {
                if (lookup === current) findViewById<TextView>(R.id.body).text = summary(named)
            }
        }
    }

    private fun edit() {
        editing = true
        show(
            Screen.EDIT,
            primary = R.string.review to {
                val text = editor.text.toString()
                when {
                    text.isEmpty() -> editor.error = getString(R.string.text_hint)
                    text.length > 32768 -> editor.error = getString(R.string.text_limit)
                    else -> review(text.toByteArray())
                }
            },
            secondary = R.string.back to { actions() },
        )
        editor.requestFocus()
    }

    private fun select(uris: List<Uri>) {
        if (uris.size > 256) {
            actions(getString(R.string.select_files))
            return
        }
        show(Screen.FILES, getString(R.string.send_files))
        // Leaving the screen clears this. A slow lookup must not replace
        // the files that the user picks after that.
        val current = Any()
        lookup = current
        thread(name = "documents") {
            val files = try {
                uris.map {
                    require(it.scheme == "content")
                    Document.selected(contentResolver, it)
                }
            } catch (_: Exception) {
                emptyList()
            }
            mainExecutor.execute {
                if (lookup === current) {
                    val invalid = files.indexOfFirst { !it.valid() }
                    when {
                        files.isEmpty() -> actions(getString(R.string.file_error))
                        invalid >= 0 -> actions(getString(R.string.invalid_file, invalid + 1))
                        else -> reviewFiles(files)
                    }
                }
            }
        }
    }

    private fun reviewFiles(files: List<Document>, error: String = "") {
        val prefix = if (error.isEmpty()) "" else error + "\n\n"
        show(
            Screen.FILES, prefix + describe(files),
            R.string.send to { send(Message.Upload(files)) },
            R.string.back to { actions() },
        )
    }

    private fun checkProgress() {
        val left = TRANSFER_MS - (session?.idleMs ?: TRANSFER_MS)
        if (left > 0) timer.postDelayed(timeout, left) else end(getString(R.string.timeout))
    }

    private fun decline() {
        val pending = waitingForFolder ?: return
        waitingForFolder = null
        incoming = emptyList()
        show(Screen.CONNECTING, getString(R.string.declining))
        timer.postDelayed(timeout, TRANSFER_MS)
        pending.decline { end(getString(R.string.declined)) }
    }

    private fun receivedText(text: String) {
        reset()
        val preview = textPreview(text)
        val copy = if (preview.truncated) R.string.copy_full_text else R.string.copy_text
        show(
            Screen.RECEIVED, preview.display,
            copy to {
                val clip = ClipData.newPlainText(getString(R.string.text), text)
                clip.description.extras = PersistableBundle().apply {
                    putBoolean(ClipDescription.EXTRA_IS_SENSITIVE, true)
                }
                getSystemService(ClipboardManager::class.java)?.setPrimaryClip(clip)
            },
            R.string.new_session to ::pair,
        )
        if (preview.truncated) findViewById<TextView>(R.id.title).setText(R.string.text_preview)
    }

    private fun offer(files: List<Document>) {
        timer.removeCallbacks(timeout)
        incoming = files
        waitingForFolder = transfer
        show(
            Screen.OFFER, describe(files),
            R.string.accept to { pickFolder.launch(null) },
            R.string.decline to ::decline,
        )
    }

    private fun scan() {
        val active = session ?: return
        show(Screen.SCAN, secondary = R.string.back to { actions() })
        findViewById<TextView>(R.id.scan_status).text =
            getString(R.string.look_for_qr, active.transfersSent + 1)
        scanner.start()
    }

    private fun checkScan(bytes: ByteArray) {
        val text = bytes.toString(Charsets.UTF_8)
        if (dialog != null) return
        val status = findViewById<TextView>(R.id.scan_status)
        when (screen) {
            Screen.PAIR -> {
                val before = reader.progress
                val invite = reader.read(text)
                val progress = reader.progress
                val version = reader.otherVersion
                when {
                    invite != null -> {
                        session = newSession(applicationContext, invite)
                        send(Message.Pairing(invite.text))
                    }
                    version != null -> {
                        val newer = version > Invitation.VERSION
                        end(getString(if (newer) R.string.update_app else R.string.update_computer))
                    }
                    progress == null -> status.setText(R.string.not_pair)
                    progress != before -> status.text = getString(R.string.frame_progress, progress)
                }
            }
            Screen.VERIFY -> {
                if (text.startsWith("QROC1:")) send(Message.Verification(text))
            }
            Screen.SCAN -> {
                review(bytes)
            }
            else -> Unit
        }
    }

    private fun review(bytes: ByteArray, error: String = "") {
        reviewed = bytes
        val back = if (editing) R.string.edit to ::edit else R.string.scan_again to ::scan
        show(
            Screen.REVIEW, error,
            R.string.send to { send(Message.Scan(bytes, editing)) },
            back,
        )
    }

    /** The computer is still waiting for the same transfer counter. */
    private fun unsent(message: Message, error: String) {
        when (message) {
            is Message.Scan -> review(message.bytes, error)
            is Message.Upload -> reviewFiles(message.files, error)
            Message.Download -> show(
                Screen.RETRY_DOWNLOAD, error,
                R.string.try_again to { send(message) },
                R.string.end_session to { end(getString(R.string.ended)) },
            )
            is Message.Pairing, is Message.Verification -> end(error)
        }
    }

    private fun send(message: Message) {
        val active = session ?: return
        val stage = when (message) {
            is Message.Pairing -> R.string.introducing
            is Message.Verification -> R.string.confirming
            is Message.Scan, is Message.Upload -> R.string.sending
            Message.Download -> R.string.receiving
        }
        transfer = Transfer(
            applicationContext, active, message,
            onLocalNetwork = {
                timer.removeCallbacks(timeout)
                transfer = null
                afterLocalNetwork = { granted ->
                    if (granted) send(message)
                    else unsent(message, getString(R.string.local_network_denied))
                }
                localNetwork.launch(ACCESS_LOCAL_NETWORK)
            },
            onOffer = ::offer,
            onText = ::receivedText,
            onProgress = { status ->
                findViewById<TextView>(R.id.title).setText(R.string.transfer_title)
                findViewById<TextView>(R.id.body).text = status
            },
            onSent = { folder, files ->
                timer.removeCallbacks(timeout)
                transfer = null
                when (message) {
                    is Message.Pairing -> verify()
                    is Message.Verification -> {
                        active.confirm()
                        active.watch { lost ->
                            mainExecutor.execute {
                                if (session === active) {
                                    end(getString(if (lost) R.string.contact_lost else R.string.computer_left))
                                }
                            }
                        }
                        if (active.download) send(Message.Download) else actions()
                    }
                    is Message.Scan -> sent(active, Sent.Payload(message.bytes, message.typed))
                    is Message.Upload -> sent(active, Sent.Files(files))
                    Message.Download -> saved(folder, files)
                }
            },
            onUnsent = { error ->
                timer.removeCallbacks(timeout)
                transfer = null
                unsent(message, error)
            },
            onError = ::end,
        )
        connecting(stage)
        transfer?.start()
    }

    private fun connecting(stage: Int) {
        val active = session ?: return
        show(
            Screen.CONNECTING, getString(stage, active.relay.toString().lowercase()),
            secondary = R.string.end_session to ::confirmCancel,
        )
        timer.postDelayed(timeout, TRANSFER_MS)
    }

    /** Lays out a JSON text with a colour for each kind of value, and hides nothing. */
    private fun pretty(tokens: List<Token>): CharSequence {
        // Android takes seconds to lay out some thousand colours, and the app
        // doesn't respond meanwhile.
        if (tokens.count { it.kind != Token.Kind.PLAIN } > MAX_COLORED) {
            return tokens.joinToString("") {
                if (it.kind == Token.Kind.PLAIN) it.text else escape(it.text)
            }
        }
        val result = SpannableStringBuilder()
        for (token in tokens) {
            val color = when (token.kind) {
                Token.Kind.NAME -> R.color.json_name
                Token.Kind.STRING -> R.color.json_string
                Token.Kind.NUMBER -> R.color.json_number
                Token.Kind.WORD -> R.color.json_word
                Token.Kind.PLAIN -> null
            }
            if (color == null) {
                result.append(token.text)
            } else {
                val span = ForegroundColorSpan(getColor(color))
                result.append(escape(token.text), span, SPAN_EXCLUSIVE_EXCLUSIVE)
            }
        }
        return result
    }

    private fun show(
        next: Screen,
        text: String = "",
        primary: Pair<Int, () -> Unit>? = null,
        secondary: Pair<Int, () -> Unit>? = null,
        item: Sent? = null,
    ) {
        if (screen == Screen.EDIT && next != Screen.EDIT) {
            getSystemService(InputMethodManager::class.java)?.hideSoftInputFromWindow(editor.windowToken, 0)
            editor.clearFocus()
        }
        if (screen == Screen.CONNECTING) dialog?.dismiss()
        screen = next
        updateExpiry()
        editor.isVisible = next == Screen.EDIT
        findViewById<View>(R.id.actions).isVisible = next == Screen.ACTIONS
        if (!next.scanning) scanner.stop()
        scroll.scrollTo(0, 0)
        findViewById<View>(R.id.scanning).isVisible = next.scanning
        findViewById<TextView>(R.id.title).setText(next.title)
        findViewById<ImageView>(R.id.illustration).apply {
            isVisible = next.icon != 0
            setImageResource(next.icon)
        }
        findViewById<View>(R.id.receipt).isVisible = next == Screen.SENT
        findViewById<TextView>(R.id.sent_summary).text =
            if (next == Screen.SENT && item != null) summary(item) else ""

        val body = findViewById<TextView>(R.id.body)
        body.isVisible = text.isNotEmpty()
        body.text = text
        showData(item)
        for ((id, button) in listOf(R.id.primary to primary, R.id.secondary to secondary)) {
            findViewById<Button>(id).apply {
                isVisible = button != null
                isEnabled = true
                setOnClickListener(null)
                if (button != null) {
                    setText(button.first)
                    setOnClickListener { button.second() }
                }
            }
        }
        // The receiver may need a while, and Android could stop the transfer
        // if the screen went dark meanwhile.
        val sending = transfer != null && next != Screen.OFFER
        findViewById<View>(R.id.navigation).isVisible = !sending
        window.setFlags(if (sending) FLAG_KEEP_SCREEN_ON else 0, FLAG_KEEP_SCREEN_ON)
    }

    private fun showData(item: Sent?) {
        val panel = findViewById<View>(R.id.json_panel)
        val toggle = findViewById<Button>(R.id.toggle_json)
        fun expand(expanded: Boolean) {
            panel.isVisible = expanded
            toggle.setText(
                when {
                    item is Sent.Files -> if (expanded) R.string.hide_files else R.string.view_files
                    expanded -> R.string.hide_json
                    else -> R.string.view_json
                },
            )
        }
        val label = findViewById<TextView>(R.id.data_label)
        val data = findViewById<TextView>(R.id.json)
        data.text = ""
        val bytes = if (screen == Screen.REVIEW) reviewed else (item as? Sent.Payload)?.bytes
        if (item is Sent.Files) {
            label.setText(R.string.files)
            data.text = fileEntries(item.documents)
        } else if (bytes != null) {
            val text = bytes.toString(Charsets.UTF_8)
            val tokens = formatJson(text)
            when {
                '\u0000' in text || !text.toByteArray().contentEquals(bytes) -> {
                    label.text = resources.getQuantityString(R.plurals.binary, bytes.size, bytes.size)
                    data.text = bytes.asList().chunked(8).joinToString("\n") { row ->
                        row.joinToString(" ") { "%02X".format(it.toInt() and 255) }
                    }
                }
                tokens != null -> {
                    label.setText(R.string.json)
                    data.text = pretty(tokens)
                }
                else -> {
                    label.setText(R.string.text)
                    data.text = text.split('\n').joinToString("\n", transform = ::escape)
                }
            }
        }
        toggle.isVisible = screen == Screen.SENT || (screen == Screen.ENDED && item is Sent.Files)
        toggle.setOnClickListener { expand(!panel.isVisible) }
        expand(screen == Screen.REVIEW || screen == Screen.HISTORY)
    }
}

private var View.isVisible: Boolean
    get() = visibility == View.VISIBLE
    set(value) {
        visibility = if (value) View.VISIBLE else View.GONE
    }
