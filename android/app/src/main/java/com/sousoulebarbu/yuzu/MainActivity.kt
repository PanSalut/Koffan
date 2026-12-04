package com.sousoulebarbu.yuzu

import android.app.Activity
import android.content.Intent
import android.graphics.Insets
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.view.Gravity
import android.view.View
import android.view.WindowInsets
import android.view.inputmethod.EditorInfo
import android.view.inputmethod.InputMethodManager
import android.webkit.CookieManager
import android.webkit.WebChromeClient
import android.webkit.WebResourceError
import android.webkit.WebResourceRequest
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.Button
import android.widget.EditText
import android.widget.FrameLayout
import android.widget.LinearLayout
import android.widget.TextView
import androidx.webkit.WebViewCompat
import androidx.webkit.WebViewFeature
import org.json.JSONObject
import java.net.URI
import java.util.Locale

class MainActivity : Activity() {
    private lateinit var root: FrameLayout
    private var browser: WebView? = null
    private var origin: String? = null
    private var screen: View? = null

    private val workerChange: (String) -> Unit = { changed ->
        runOnUiThread { if (changed == origin) notifyPage() }
    }

    @Suppress("DEPRECATION")
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        root = FrameLayout(this)
        root.setOnApplyWindowInsetsListener { view, insets ->
            if (Build.VERSION.SDK_INT >= 30) {
                val handled = WindowInsets.Type.systemBars() or
                    WindowInsets.Type.displayCutout() or WindowInsets.Type.ime()
                val avoid = insets.getInsets(handled)
                view.setPadding(avoid.left, avoid.top, avoid.right, avoid.bottom)
                // The native container already made room for these areas.
                // Send zeroes so WebView still receives updates as the keyboard moves.
                WindowInsets.Builder(insets).setDisplayCutout(null)
                    .setInsets(handled, Insets.NONE).build()
            } else {
                view.setPadding(insets.systemWindowInsetLeft, insets.systemWindowInsetTop,
                    insets.systemWindowInsetRight, insets.systemWindowInsetBottom)
                val remaining = insets.replaceSystemWindowInsets(0, 0, 0, 0)
                if (Build.VERSION.SDK_INT >= 28) remaining.consumeDisplayCutout() else remaining
            }
        }
        setContentView(root)
        val savedOrigin = getPreferences(MODE_PRIVATE).getString("server", null)
        val serverDraft = savedInstanceState?.getString(SERVER_DRAFT)
        if (serverDraft != null || savedOrigin == null) showSetup(serverDraft.orEmpty())
        else open(savedOrigin, savedInstanceState)
    }

    override fun onStart() {
        super.onStart()
        QueueStore.onWorkerChange = workerChange
    }

    override fun onResume() {
        super.onResume()
        browser?.onResume()
        notifyPage()
    }

    override fun onPause() {
        browser?.onPause()
        super.onPause()
    }

    override fun onStop() {
        if (QueueStore.onWorkerChange === workerChange) QueueStore.onWorkerChange = null
        super.onStop()
    }

    override fun onSaveInstanceState(outState: Bundle) {
        browser?.saveState(outState)
        if (screen?.id == R.id.server_setup_screen) {
            screen?.findViewById<EditText>(R.id.server_address)?.let {
                outState.putString(SERVER_DRAFT, it.text.toString())
            }
        }
        super.onSaveInstanceState(outState)
    }

    override fun onDestroy() {
        closeBrowser()
        super.onDestroy()
    }

    @Suppress("DEPRECATION")
    override fun onBackPressed() {
        val web = browser
        if (screen == null && web?.canGoBack() == true) web.goBack() else super.onBackPressed()
    }

    private fun showSetup(previous: String = "") {
        closeBrowser()
        val setup = layoutInflater.inflate(R.layout.server_setup, root, false)
        val panel = setup.findViewById<View>(R.id.server_setup_panel)
        val address = setup.findViewById<EditText>(R.id.server_address)
        val openButton = setup.findViewById<Button>(R.id.open_yuzu)
        val maxWidth = resources.getDimensionPixelSize(R.dimen.server_setup_max_width)
        setup.addOnLayoutChangeListener { view, left, _, right, _, _, _, _, _ ->
            val available = right - left - view.paddingLeft - view.paddingRight
            val width = minOf(available, maxWidth)
            if (width > 0 && panel.layoutParams.width != width) {
                panel.layoutParams = panel.layoutParams.apply { this.width = width }
            }
        }
        address.setText(previous)
        openButton.setOnClickListener {
            val server = normalizedOrigin(address.text.toString())
            if (server == null) {
                address.requestFocus()
                address.error = getString(R.string.server_setup_invalid_address)
                return@setOnClickListener
            }
            getSystemService(InputMethodManager::class.java)
                ?.hideSoftInputFromWindow(address.windowToken, 0)
            getPreferences(MODE_PRIVATE).edit().putString("server", server).apply()
            open(server)
        }
        address.setOnEditorActionListener { _, action, _ ->
            if (action == EditorInfo.IME_ACTION_GO) openButton.performClick() else false
        }
        showPanel(setup)
        panel.requestFocus()
    }

    private fun open(server: String, savedState: Bundle? = null) {
        closeBrowser()
        hideScreen()
        origin = server
        if (!WebViewFeature.isFeatureSupported(WebViewFeature.WEB_MESSAGE_LISTENER)) {
            showScreen("Mise à jour nécessaire", "Mettez à jour Android System WebView pour ouvrir Yuzu.") {
                button("Réessayer") { open(server) }
            }
            return
        }

        val web = WebView(this)
        web.settings.apply {
            javaScriptEnabled = true
            domStorageEnabled = true
            allowFileAccess = false
            allowContentAccess = false
            mixedContentMode = android.webkit.WebSettings.MIXED_CONTENT_NEVER_ALLOW
        }
        CookieManager.getInstance().setAcceptThirdPartyCookies(web, false)
        web.webChromeClient = WebChromeClient()
        val compactLayout = assets.open("compact-layout.js").bufferedReader().use { it.readText() }
        val layoutAtDocumentStart = WebViewFeature.isFeatureSupported(WebViewFeature.DOCUMENT_START_SCRIPT)
        if (layoutAtDocumentStart) {
            WebViewCompat.addDocumentStartJavaScript(web, compactLayout, setOf(server))
        }
        WebViewCompat.addWebMessageListener(web, "YuzuAndroid", setOf(server)) { _, message, source, mainFrame, reply ->
            if (!mainFrame || normalizedOrigin(source.toString()) != server) return@addWebMessageListener
            val data = message.data ?: return@addWebMessageListener
            QueueStore.io.execute {
                val response = JSONObject()
                try {
                    val request = JSONObject(data)
                    response.put("id", request.getLong("id"))
                    response.put("value", handleBridge(server, request) ?: JSONObject.NULL)
                } catch (_: Exception) {
                    response.put("error", "Le stockage Android de Yuzu est indisponible.")
                }
                runOnUiThread { if (browser === web) reply.postMessage(response.toString()) }
            }
        }
        web.webViewClient = object : WebViewClient() {
            override fun shouldOverrideUrlLoading(view: WebView, request: WebResourceRequest): Boolean {
                val url = request.url
                if (originFromUrl(url) == server) return false
                if (request.isForMainFrame && request.hasGesture() && url.scheme == "https") {
                    val intent = Intent(Intent.ACTION_VIEW, url).addCategory(Intent.CATEGORY_BROWSABLE)
                    if (intent.resolveActivity(packageManager) != null) startActivity(intent)
                }
                return true
            }

            override fun onPageFinished(view: WebView, url: String) {
                QueueStore.io.execute { CookieManager.getInstance().flush() }
                if (!layoutAtDocumentStart && originFromUrl(Uri.parse(url)) == server) {
                    view.evaluateJavascript(compactLayout, null)
                }
                if (Uri.parse(url).path == "/login") view.clearHistory()
                verifyProtocol(view, url, server)
                notifyPage()
            }

            override fun onReceivedError(view: WebView, request: WebResourceRequest, error: WebResourceError) {
                if (!request.isForMainFrame || browser !== view) return
                showScreen("Yuzu est inaccessible",
                    "Vérifiez la connexion et l’adresse du serveur. L’application doit avoir été ouverte en ligne une première fois.") {
                    button("Réessayer") {
                        hideScreen()
                        view.loadUrl(request.url.toString())
                    }
                    button("Changer de serveur") { showSetup(server) }
                }
            }
        }

        browser = web
        root.addView(web, 0, FrameLayout.LayoutParams(-1, -1))
        if (savedState == null || web.restoreState(savedState) == null) web.loadUrl("$server/")
    }

    private fun handleBridge(server: String, request: JSONObject): Any? {
        val owner = request.getString("owner")
        require(owner == "shared" || OWNER.matches(owner))
        val app = applicationContext
        return when (request.getString("action")) {
            "open" -> {
                val record = QueueStore.open(app, server, owner)
                SyncWorker.registerRecovery(app, server)
                if (record != null && record.getJSONArray("operations").length() > 0) {
                    if (record.has("native_error")) SyncWorker.schedule(app, server)
                    else SyncWorker.recover(app, server)
                }
                true
            }
            "read" -> QueueStore.read(app, server)?.takeIf { it.getString("owner") == owner }
            "write" -> QueueStore.compareAndSet(app, server, request)
            "retry" -> QueueStore.update(app, server) { record, save ->
                if (record == null || record.getString("owner") != owner || record.getJSONArray("operations").length() == 0) {
                    return@update false
                }
                if (record.has("native_error")) {
                    record.remove("native_error")
                    save()
                    QueueStore.onWorkerChange?.invoke(server)
                }
                SyncWorker.schedule(app, server)
                true
            }
            else -> error("Unknown Yuzu message")
        }
    }

    private fun notifyPage() {
        browser?.evaluateJavascript("window.dispatchEvent(new Event('yuzu:native-queue'));", null)
    }

    private fun verifyProtocol(view: WebView, url: String, server: String) {
        view.evaluateJavascript("""
            Boolean(document.querySelector('meta[name="koffan-offline-owner"]') &&
                window.YuzuAndroidProtocol !== 1)
        """.trimIndent()) { mismatch ->
            if (mismatch != "true" || browser !== view || view.url != url || screen != null) {
                return@evaluateJavascript
            }
            showScreen("Serveur Yuzu à mettre à jour",
                "Déployez la version de Yuzu fournie avec cet APK pour activer la synchronisation Android.") {
                button("Réessayer") {
                    hideScreen()
                    view.reload()
                }
                button("Changer de serveur") { showSetup(server) }
            }
        }
    }

    private fun closeBrowser() {
        val web = browser ?: return
        browser = null
        root.removeView(web)
        web.destroy()
    }

    private fun hideScreen() {
        screen?.let(root::removeView)
        screen = null
    }

    private fun showScreen(title: String, message: String, content: LinearLayout.() -> Unit) {
        val padding = (24 * resources.displayMetrics.density).toInt()
        val panel = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            gravity = Gravity.CENTER_VERTICAL
            setBackgroundColor(0xFFF9FAFB.toInt())
            setPadding(padding, padding, padding, padding)
            addView(TextView(context).apply {
                text = title
                textSize = 25f
            })
            addView(TextView(context).apply {
                text = message
                textSize = 16f
                setPadding(0, padding / 2, 0, padding)
            })
            content()
        }
        showPanel(panel)
    }

    private fun showPanel(panel: View) {
        hideScreen()
        screen = panel
        root.addView(panel, FrameLayout.LayoutParams(-1, -1))
    }

    private fun LinearLayout.button(label: String, action: () -> Unit) {
        addView(Button(context).apply {
            text = label
            setOnClickListener { action() }
        })
    }

    companion object {
        private const val SERVER_DRAFT = "serverDraft"
        private val OWNER = Regex("[0-9]+:[0-9]+")

        private fun normalizedOrigin(value: String): String? {
            val parsed = try { URI(value.trim()) } catch (_: Exception) { return null }
            if (!parsed.scheme.equals("https", ignoreCase = true) || parsed.host == null ||
                parsed.rawUserInfo != null || parsed.rawQuery != null || parsed.rawFragment != null ||
                parsed.rawPath !in listOf("", "/") ||
                (parsed.port != -1 && parsed.port !in 1..65535)
            ) return null
            val host = parsed.host.lowercase(Locale.ROOT)
            val port = if (parsed.port == -1 || parsed.port == 443) "" else ":${parsed.port}"
            return "https://$host$port"
        }

        private fun originFromUrl(url: Uri): String? {
            val authority = url.encodedAuthority ?: return null
            return normalizedOrigin("${url.scheme}://$authority")
        }
    }
}
