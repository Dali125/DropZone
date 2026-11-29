package com.dropzone.dropzone_app.overlay

import android.animation.Animator
import android.animation.AnimatorListenerAdapter
import android.animation.ValueAnimator
import android.annotation.SuppressLint
import android.content.Context
import android.content.Intent
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.LinearGradient
import android.graphics.Paint
import android.graphics.PixelFormat
import android.graphics.RadialGradient
import android.graphics.RuntimeShader
import android.graphics.Shader
import android.graphics.Typeface
import android.graphics.drawable.GradientDrawable
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.os.VibrationEffect
import android.os.Vibrator
import android.os.VibratorManager
import android.provider.Settings
import android.text.TextUtils
import android.util.TypedValue
import android.view.Gravity
import android.view.View
import android.view.WindowManager
import android.view.animation.DecelerateInterpolator
import android.view.animation.OvershootInterpolator
import android.widget.FrameLayout
import android.widget.LinearLayout
import android.widget.TextView
import androidx.annotation.RequiresApi
import com.dropzone.dropzone_app.MainActivity

/**
 * Renders the NameDrop-style top-edge liquid distortion wave outside the app via
 * SYSTEM_ALERT_WINDOW (using Android 13+ AGSL RuntimeShader with Canvas fallback),
 * paired with synchronized tactile haptic feedback and a quick-share peer card.
 */
class ProximityOverlayManager(private val context: Context) {
    companion object {
        const val EXTRA_NAMEDROP_DEVICE_ID = "namedrop_device_id"
        private const val AUTO_DISMISS_MS = 5500L

        private const val AGSL_WAVE_SHADER = """
            uniform float2 uResolution;
            uniform float uTime;
            uniform float uProgress;
            uniform float uIntensity;

            half4 main(float2 fragCoord) {
                float2 res = max(uResolution, float2(1.0, 1.0));
                float2 origin = float2(res.x * 0.5, 0.0);
                float maxR = length(float2(res.x * 0.65, res.y)) * 1.18;
                float radius = mix(-20.0, maxR, uProgress);

                float energy = sin(clamp(uProgress, 0.0, 1.0) * 3.14159265) * uIntensity;
                float glow = smoothstep(0.0, 0.07, uProgress) * (1.0 - smoothstep(0.74, 1.0, uProgress)) * uIntensity;

                // Bowed organic wave front
                float2 raw = fragCoord - origin;
                float squash = 0.68;
                float mx = raw.x * squash;
                float2 v = float2(mx, raw.y);
                float l = max(length(v), 1.0);
                float2 grad = float2(v.x * squash, v.y) / l;
                float g = max(length(grad), 0.001);
                float s = mx * 0.0058;
                float bend = 0.62 * sin(s + uTime * 1.1) + 0.38 * sin(s * 2.1 - uTime * 1.5 + 1.7);
                float d = (l - radius) / g + (18.0 * energy) * bend;

                float lead = 68.0;
                float tail = 240.0;
                float along = raw.x * 0.0068;
                float lobes = 0.5 + 0.5 * sin(along * 1.3 + uTime * 1.4) * cos(along * 0.6 - uTime * 0.7 + 1.2);

                float bandA = 0.0;
                if (glow > 0.0 && d < lead) {
                    if (d >= 0.0) {
                        float k = 1.0 - d / lead;
                        bandA = k * k * k * (k * (k * 6.0 - 15.0) + 10.0);
                    } else {
                        bandA = pow(1.0 - clamp(-d / (tail * mix(0.6, 1.3, lobes)), 0.0, 1.0), 2.2);
                    }
                    bandA *= glow * 0.86;
                }

                // Subtle screen-edge rim glow
                float edgeX = min(fragCoord.x, res.x - fragCoord.x);
                float edgeY = min(fragCoord.y, res.y - fragCoord.y);
                float inset = min(edgeX, edgeY);
                float rimHug = exp(-(inset * inset) / 360.0);
                float reached = 1.0 - smoothstep(-lead * 0.7, lead * 0.5, d);
                float rimA = rimHug * reached * glow * 0.58;

                float total = clamp(1.0 - (1.0 - bandA) * (1.0 - rimA), 0.0, 0.94);
                if (total <= 0.001) {
                    return half4(0.0);
                }

                float phase = fract(0.58 + along * 0.22 + uTime * 0.16 + d * 0.0014);
                half3 coral  = half3(0.98, 0.45, 0.40);
                half3 cyan   = half3(0.22, 0.78, 0.98);
                half3 indigo = half3(0.49, 0.40, 0.98);
                half3 mint   = half3(0.20, 0.90, 0.68);

                half3 col = mix(indigo, cyan, smoothstep(0.0, 0.35, phase));
                col = mix(col, mint, smoothstep(0.35, 0.65, phase));
                col = mix(col, coral, smoothstep(0.65, 1.0, phase) * 0.65);

                // Crisp bright crest near d = 0
                float crest = exp(-((d + 6.0) * (d + 6.0)) / 520.0);
                col = mix(col, half3(0.95, 0.98, 1.0), crest * 0.68);

                return half4(col * total, total);
            }
        """
    }

    private val mainHandler = Handler(Looper.getMainLooper())
    private val windowManager = context.getSystemService(Context.WINDOW_SERVICE) as WindowManager

    private var activeContainer: FrameLayout? = null
    private var activeAnimator: ValueAnimator? = null
    private var autoDismissRunnable: Runnable? = null

    fun canDrawOverlays(): Boolean = Settings.canDrawOverlays(context)

    fun playHaptics() {
        triggerHaptics()
    }

    fun showNameDropWave(deviceId: String, peerName: String, peerOs: String, rssi: Int) {
        mainHandler.post {
            triggerHaptics()
            if (!canDrawOverlays()) return@post
            dismissInternal()

            val root = FrameLayout(context)
            val waveView = WaveOverlayView(context).apply {
                layoutParams = FrameLayout.LayoutParams(
                    FrameLayout.LayoutParams.MATCH_PARENT,
                    FrameLayout.LayoutParams.MATCH_PARENT
                )
            }
            root.addView(waveView)

            val card = buildPeerCard(deviceId, peerName, peerOs, rssi)
            val cardParams = FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT,
                FrameLayout.LayoutParams.WRAP_CONTENT,
                Gravity.TOP or Gravity.CENTER_HORIZONTAL
            ).apply {
                topMargin = dp(52)
                marginStart = dp(20)
                marginEnd = dp(20)
            }
            card.alpha = 0f
            card.translationY = -dp(24).toFloat()
            card.scaleX = 0.92f
            card.scaleY = 0.92f
            root.addView(card, cardParams)

            root.setOnClickListener { dismiss() }

            val params = WindowManager.LayoutParams(
                WindowManager.LayoutParams.MATCH_PARENT,
                WindowManager.LayoutParams.MATCH_PARENT,
                WindowManager.LayoutParams.TYPE_APPLICATION_OVERLAY,
                WindowManager.LayoutParams.FLAG_NOT_FOCUSABLE or
                    WindowManager.LayoutParams.FLAG_LAYOUT_IN_SCREEN or
                    WindowManager.LayoutParams.FLAG_LAYOUT_NO_LIMITS,
                PixelFormat.TRANSLUCENT
            ).apply {
                gravity = Gravity.TOP or Gravity.START
            }

            runCatching {
                windowManager.addView(root, params)
                activeContainer = root
            }.onFailure {
                return@post
            }

            card.animate()
                .alpha(1f)
                .translationY(0f)
                .scaleX(1f)
                .scaleY(1f)
                .setDuration(460L)
                .setInterpolator(OvershootInterpolator(1.1f))
                .start()

            val animator = ValueAnimator.ofFloat(0f, 1f).apply {
                duration = 1900L
                interpolator = DecelerateInterpolator(1.35f)
                addUpdateListener { anim ->
                    val frac = anim.animatedFraction
                    waveView.update(
                        progress = frac,
                        timeSec = anim.currentPlayTime / 1000f,
                        intensity = 1f
                    )
                }
            }
            activeAnimator = animator
            animator.start()

            val dismissTask = Runnable { dismiss() }
            autoDismissRunnable = dismissTask
            mainHandler.postDelayed(dismissTask, AUTO_DISMISS_MS)
        }
    }

    fun dismiss() {
        mainHandler.post { dismissInternal() }
    }

    private fun dismissInternal() {
        autoDismissRunnable?.let { mainHandler.removeCallbacks(it) }
        autoDismissRunnable = null
        activeAnimator?.cancel()
        activeAnimator = null

        val view = activeContainer ?: return
        activeContainer = null
        view.animate()
            .alpha(0f)
            .setDuration(220L)
            .setListener(object : AnimatorListenerAdapter() {
                override fun onAnimationEnd(animation: Animator) {
                    runCatching { windowManager.removeViewImmediate(view) }
                }
            })
            .start()
    }

    @SuppressLint("SetTextI18n")
    private fun buildPeerCard(deviceId: String, peerName: String, peerOs: String, rssi: Int): LinearLayout {
        val bg = GradientDrawable(
            GradientDrawable.Orientation.TOP_BOTTOM,
            intArrayOf(Color.argb(245, 15, 23, 42), Color.argb(242, 24, 34, 61))
        ).apply {
            cornerRadius = dp(28).toFloat()
            setStroke(dp(1), Color.argb(145, 56, 189, 248))
        }

        val launchShare = {
            val launch = Intent(context, MainActivity::class.java).apply {
                flags = Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP
                putExtra(EXTRA_NAMEDROP_DEVICE_ID, deviceId)
            }
            context.startActivity(launch)
            dismiss()
        }

        val card = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            background = bg
            setPadding(dp(18), dp(10), dp(16), dp(14))
            elevation = dp(18).toFloat()
            setOnClickListener { launchShare() }
        }

        // Subtle top notch / pill indicator
        val handle = View(context).apply {
            background = GradientDrawable().apply {
                cornerRadius = dp(4).toFloat()
                setColor(Color.argb(90, 148, 163, 184))
            }
        }
        card.addView(
            handle,
            LinearLayout.LayoutParams(dp(36), dp(4)).apply {
                gravity = Gravity.CENTER_HORIZONTAL
                bottomMargin = dp(10)
            }
        )

        val row = LinearLayout(context).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
        }

        val haloBg = GradientDrawable(
            GradientDrawable.Orientation.TL_BR,
            intArrayOf(Color.argb(90, 56, 189, 248), Color.argb(90, 129, 140, 248))
        ).apply {
            shape = GradientDrawable.OVAL
        }
        val halo = FrameLayout(context).apply {
            background = haloBg
            setPadding(dp(3), dp(3), dp(3), dp(3))
        }
        val badgeBg = GradientDrawable(
            GradientDrawable.Orientation.TL_BR,
            intArrayOf(Color.parseColor("#38BDF8"), Color.parseColor("#6366F1"))
        ).apply {
            shape = GradientDrawable.OVAL
        }
        val badge = TextView(context).apply {
            text = peerName.trim().firstOrNull()?.uppercaseChar()?.toString() ?: "D"
            setTextColor(Color.WHITE)
            setTypeface(Typeface.DEFAULT_BOLD)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 16f)
            gravity = Gravity.CENTER
            background = badgeBg
        }
        halo.addView(badge, FrameLayout.LayoutParams(dp(42), dp(42)))
        row.addView(halo, LinearLayout.LayoutParams(dp(48), dp(48)).apply { marginEnd = dp(13) })

        val textCol = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
        }
        val proximityLabel = if (rssi >= -50) "VERY CLOSE" else "NEARBY"
        val eyebrow = TextView(context).apply {
            text = "NAMEDROP • $proximityLabel"
            setTextColor(Color.parseColor("#38BDF8"))
            setTypeface(Typeface.DEFAULT_BOLD)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 10.5f)
            letterSpacing = 0.08f
        }
        val title = TextView(context).apply {
            text = peerName
            setTextColor(Color.WHITE)
            setTypeface(Typeface.DEFAULT_BOLD)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 16.5f)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        val subtitle = TextView(context).apply {
            val osLabel = peerOs.replaceFirstChar { it.uppercase() }
            text = "$osLabel • ${rssi} dBm • Tap to send"
            setTextColor(Color.parseColor("#CBD5E1"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 12f)
            maxLines = 1
            ellipsize = TextUtils.TruncateAt.END
        }
        textCol.addView(eyebrow)
        textCol.addView(title)
        textCol.addView(subtitle)
        row.addView(textCol, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f).apply {
            marginEnd = dp(8)
        })

        val pillBg = GradientDrawable(
            GradientDrawable.Orientation.LEFT_RIGHT,
            intArrayOf(Color.parseColor("#0EA5E9"), Color.parseColor("#6366F1"))
        ).apply {
            cornerRadius = dp(18).toFloat()
        }
        val actionText = TextView(context).apply {
            text = "Share"
            setTextColor(Color.WHITE)
            setTypeface(Typeface.DEFAULT_BOLD)
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
            background = pillBg
            setPadding(dp(16), dp(8), dp(16), dp(8))
            setOnClickListener { launchShare() }
        }
        row.addView(actionText, LinearLayout.LayoutParams(
            LinearLayout.LayoutParams.WRAP_CONTENT,
            LinearLayout.LayoutParams.WRAP_CONTENT
        ).apply { marginEnd = dp(6) })

        val closeBg = GradientDrawable().apply {
            shape = GradientDrawable.OVAL
            setColor(Color.argb(40, 148, 163, 184))
        }
        val closeBtn = TextView(context).apply {
            text = "✕"
            setTextColor(Color.parseColor("#CBD5E1"))
            setTextSize(TypedValue.COMPLEX_UNIT_SP, 13f)
            gravity = Gravity.CENTER
            background = closeBg
            setOnClickListener { dismiss() }
        }
        row.addView(closeBtn, LinearLayout.LayoutParams(dp(30), dp(30)))

        card.addView(row)
        return card
    }

    private fun triggerHaptics() {
        runCatching {
            val vibrator = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                val mgr = context.getSystemService(Context.VIBRATOR_MANAGER_SERVICE) as? VibratorManager
                mgr?.defaultVibrator
            } else {
                @Suppress("DEPRECATION")
                context.getSystemService(Context.VIBRATOR_SERVICE) as? Vibrator
            } ?: return

            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                // AirDrop-style tactile swell + crisp lock-in thump
                val timings = longArrayOf(0, 28, 45, 55, 55, 110)
                val amplitudes = intArrayOf(0, 70, 0, 145, 0, 240)
                vibrator.vibrate(VibrationEffect.createWaveform(timings, amplitudes, -1))
            } else {
                @Suppress("DEPRECATION")
                vibrator.vibrate(140L)
            }
        }
    }

    private fun dp(v: Int): Int =
        TypedValue.applyDimension(TypedValue.COMPLEX_UNIT_DIP, v.toFloat(), context.resources.displayMetrics).toInt()

    private class WaveOverlayView(context: Context) : View(context) {
        private var progress = 0f
        private var timeSec = 0f
        private var intensity = 1f

        private val fallbackPaint = Paint(Paint.ANTI_ALIAS_FLAG)
        private val agslPaint = Paint(Paint.ANTI_ALIAS_FLAG)
        private val shader: RuntimeShader? = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            runCatching { RuntimeShader(AGSL_WAVE_SHADER) }.getOrNull()
        } else {
            null
        }

        fun update(progress: Float, timeSec: Float, intensity: Float) {
            this.progress = progress
            this.timeSec = timeSec
            this.intensity = intensity
            invalidate()
        }

        override fun onDraw(canvas: Canvas) {
            super.onDraw(canvas)
            val w = width.toFloat().coerceAtLeast(1f)
            val h = height.toFloat().coerceAtLeast(1f)

            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU && shader != null) {
                drawAgsl(canvas, w, h, shader)
                return
            }

            // Canvas fallback for Android 8-12 (API 26-32)
            val cx = w * 0.5f
            val maxR = kotlin.math.hypot(w * 0.6f, h * 0.9f)
            val r = (0.04f + 0.96f * progress) * maxR
            val fade = ((1f - progress) * intensity).coerceIn(0f, 1f)

            fallbackPaint.style = Paint.Style.FILL
            fallbackPaint.shader = RadialGradient(
                cx, 0f, r.coerceAtLeast(1f),
                intArrayOf(
                    Color.argb((120 * fade).toInt(), 56, 189, 248),
                    Color.argb((80 * fade).toInt(), 99, 102, 241),
                    Color.TRANSPARENT
                ),
                floatArrayOf(0f, 0.65f, 1f),
                Shader.TileMode.CLAMP
            )
            canvas.drawCircle(cx, 0f, r, fallbackPaint)

            fallbackPaint.shader = LinearGradient(
                0f, 0f, w, 0f,
                Color.parseColor("#38BDF8"),
                Color.parseColor("#818CF8"),
                Shader.TileMode.CLAMP
            )
            fallbackPaint.style = Paint.Style.STROKE
            fallbackPaint.strokeWidth = 18f * fade
            fallbackPaint.alpha = (210 * fade).toInt()
            canvas.drawCircle(cx, 0f, r, fallbackPaint)
        }

        @RequiresApi(Build.VERSION_CODES.TIRAMISU)
        private fun drawAgsl(canvas: Canvas, w: Float, h: Float, runtimeShader: RuntimeShader) {
            runtimeShader.setFloatUniform("uResolution", w, h)
            runtimeShader.setFloatUniform("uTime", timeSec)
            runtimeShader.setFloatUniform("uProgress", progress)
            runtimeShader.setFloatUniform("uIntensity", intensity)
            agslPaint.shader = runtimeShader
            canvas.drawRect(0f, 0f, w, h, agslPaint)
        }
    }
}
