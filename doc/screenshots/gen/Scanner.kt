// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package se.pxy.qroc

import android.graphics.BitmapFactory
import android.widget.Button
import android.widget.ImageView
import androidx.activity.ComponentActivity
import androidx.camera.view.PreviewView
import java.io.File

/**
 * Only the emulator build uses this camera. The recorder supplies one image
 * at a time and can take a screenshot before it lets the app read the QR.
 */
class Scanner(
    activity: ComponentActivity,
    private val preview: PreviewView,
    flash: Button,
    private val onText: (ByteArray) -> Unit,
    private val onError: (Exception) -> Unit,
) {
    private val frame = File(activity.filesDir, "frame.png")
    private val failed = File(activity.filesDir, "unreadable")
    private val scan = File(activity.filesDir, "scan")
    private val image = ImageView(activity).apply { setPadding(44, 0, 44, 0) }
    private var data: ByteArray? = null

    private val poll = object : Runnable {
        override fun run() {
            if (frame.exists()) {
                val bitmap = BitmapFactory.decodeFile(frame.path)
                image.setImageBitmap(bitmap)
                val w = bitmap.width
                val h = bitmap.height
                val pixels = IntArray(w * h)
                bitmap.getPixels(pixels, 0, w, 0, 0, w, h)
                // A fixed image never gets the small changes in angle that
                // a camera would see. Try a quarter turn if detection fails.
                data = decodePayload(ByteArray(pixels.size) { pixels[it].toByte() }, w, w, h)
                    ?: decodePayload(
                        ByteArray(pixels.size) { pixels[(h - 1 - it % h) * w + it / h].toByte() },
                        h, h, w,
                    )
                if (data == null) failed.createNewFile()
                frame.delete()
            }
            preview.postDelayed(this, 40)
            if (scan.delete()) {
                data?.let(onText) ?: onError(IllegalArgumentException("Could not read the demo QR"))
            }
        }
    }

    fun start() {
        stop()
        preview.removeAllViews()
        preview.addView(image)
        preview.post(poll)
    }

    fun stayAwake() = Unit

    fun stop() {
        preview.removeCallbacks(poll)
        image.setImageDrawable(null)
        data = null
    }

    fun close() = stop()
}
