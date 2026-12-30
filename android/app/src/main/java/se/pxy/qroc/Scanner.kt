// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package se.pxy.qroc

import android.util.Size
import android.view.View
import android.widget.Button
import androidx.activity.ComponentActivity
import androidx.camera.core.Camera
import androidx.camera.core.CameraSelector
import androidx.camera.core.ImageAnalysis
import androidx.camera.core.ImageProxy
import androidx.camera.core.Preview
import androidx.camera.core.TorchState
import androidx.camera.core.resolutionselector.ResolutionSelector
import androidx.camera.core.resolutionselector.ResolutionStrategy
import androidx.camera.lifecycle.ProcessCameraProvider
import androidx.camera.view.PreviewView
import androidx.lifecycle.Lifecycle
import java.util.concurrent.ExecutionException
import java.util.concurrent.Executors

/** Large enough for a dense code that doesn't fill the picture. */
private val ANALYSIS_SIZE = Size(1280, 960)

private const val AWAKE_MS = 60_000L

/**
 * Shows the camera in [preview] and looks for QR codes in it. The callbacks
 * run on the main thread. [onText] may run more than once for a code.
 */
class Scanner(
    private val activity: ComponentActivity,
    private val preview: PreviewView,
    private val flash: Button,
    private val onText: (ByteArray) -> Unit,
    private val onError: (Exception) -> Unit,
) {
    private val executor = Executors.newSingleThreadExecutor()
    private var camera: Camera? = null
    private var unbind: (() -> Unit)? = null
    private var session: Any? = null
    private val sleep = Runnable { preview.keepScreenOn = false }

    fun start() {
        if (session != null) return
        // A previous scan may still have work queued on either thread.
        val current = Any()
        session = current
        stayAwake()
        val future = ProcessCameraProvider.getInstance(activity)
        future.addListener({
            if (session === current) {
                try {
                    bind(future.get(), current)
                } catch (e: ExecutionException) {
                    stop()
                    onError(e)
                } catch (e: IllegalArgumentException) {
                    stop()
                    onError(e) // The device has no camera on its back.
                }
            }
        }, activity.mainExecutor)
    }

    /** Keeps the screen on for a minute. A forgotten phone can still lock itself. */
    fun stayAwake() {
        if (session == null) return
        preview.removeCallbacks(sleep)
        preview.keepScreenOn = true
        preview.postDelayed(sleep, AWAKE_MS)
    }

    fun stop() {
        session = null
        preview.removeCallbacks(sleep)
        preview.keepScreenOn = false
        hideFlash()
        unbind?.invoke()
        unbind = null
    }

    /** Stops for good when the activity ends. */
    fun close() {
        stop()
        executor.shutdown()
    }

    private fun bind(provider: ProcessCameraProvider, current: Any) {
        val view = Preview.Builder().build()
        view.setSurfaceProvider(preview.surfaceProvider)
        val strategy = ResolutionStrategy(
            ANALYSIS_SIZE,
            ResolutionStrategy.FALLBACK_RULE_CLOSEST_HIGHER_THEN_LOWER,
        )
        val analysis = ImageAnalysis.Builder()
            .setResolutionSelector(
                ResolutionSelector.Builder().setResolutionStrategy(strategy).build(),
            )
            .build()
        analysis.setAnalyzer(executor) { analyze(it, current) }
        val back = provider.bindToLifecycle(
            activity, CameraSelector.DEFAULT_BACK_CAMERA, view, analysis,
        )
        unbind = {
            analysis.clearAnalyzer()
            provider.unbind(view, analysis)
        }
        camera = back
        if (back.cameraInfo.hasFlashUnit()) {
            val state = back.cameraInfo.torchState
            state.observe(activity) {
                flash.setText(if (it == TorchState.ON) R.string.flash_off else R.string.flash_on)
            }
            flash.setOnClickListener {
                back.cameraControl.enableTorch(state.value != TorchState.ON)
            }
            flash.visibility = View.VISIBLE
        }
    }

    private fun hideFlash() {
        camera?.cameraInfo?.torchState?.removeObservers(activity)
        camera = null
        flash.setOnClickListener(null)
        flash.visibility = View.GONE
    }

    private fun analyze(image: ImageProxy, current: Any) = image.use {
        // The first plane is the brightness, with one byte per pixel.
        val plane = it.planes[0]
        val stride = plane.rowStride
        // The last row may lack its padding, which the decoder expects.
        val luma = ByteArray(stride * it.height)
        plane.buffer.get(luma, 0, minOf(luma.size, plane.buffer.remaining()))
        val text = decodePayload(luma, stride, it.width, it.height)
        if (text != null) activity.mainExecutor.execute {
            if (session === current && activity.lifecycle.currentState == Lifecycle.State.RESUMED) {
                onText(text)
            }
        }
    }
}
