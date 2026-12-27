package expo.modules.karmaxfleet

import android.app.Application
import android.content.Context
import com.facebook.react.modules.network.OkHttpClientFactory
import com.facebook.react.modules.network.OkHttpClientProvider
import expo.modules.core.interfaces.ApplicationLifecycleListener
import expo.modules.core.interfaces.Package
import okhttp3.OkHttpClient
import java.io.File
import kotlin.concurrent.thread

/**
 * React Native's client, which Expo's `fetch` uses as well, keeps answers on the disk for
 * the whole app. An answer that a fleet gave to one person could come back for the next
 * one. So there is no cache, and what older builds left is thrown away.
 */
class KarmaxFleetPackage : Package {
  override fun createApplicationLifecycleListeners(context: Context): List<ApplicationLifecycleListener> =
    listOf(
      object : ApplicationLifecycleListener {
        override fun onCreate(application: Application) {
          OkHttpClientProvider.setOkHttpClientFactory(
            object : OkHttpClientFactory {
              // Without a context it has no cache.
              override fun createNewNetworkModuleClient(): OkHttpClient =
                OkHttpClientProvider.createClientBuilder().build()
            },
          )
          val old = File(application.cacheDir, "http-cache")
          if (old.exists()) thread { old.deleteRecursively() }
        }
      },
    )
}
