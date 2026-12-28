import Expo
import ExpoModulesCore
import UIKit

/// Expo's `fetch` keeps answers in the cache the whole app shares and does not honour
/// `cache: 'no-store'`. An answer that a fleet gave to one person could come back for the
/// next one, after a 304. So its session has no cache, and what older builds left is
/// thrown away once.
public final class NoSharedCache: ExpoAppDelegateSubscriber {
  private static let done = "karmax.fleet.shared-cache-emptied"

  /// Before React Native begins: Expo makes its one session with the first request.
  public func application(
    _ application: UIApplication, willFinishLaunchingWithOptions launchOptions: [UIApplication.LaunchOptionsKey: Any]? = nil
  ) -> Bool {
    ExpoFetchCustomExtension.setCustomURLSessionConfigurationProvider {
      // As Expo's own, but for the cache.
      let made = URLSessionConfiguration.default
      made.httpShouldSetCookies = true
      made.httpCookieAcceptPolicy = .always
      made.httpCookieStorage = HTTPCookieStorage.shared
      if Bundle.main.object(forInfoDictionaryKey: "ReactNetworkForceWifiOnly") as? Bool == true { made.allowsCellularAccess = false }
      made.urlCache = nil
      made.requestCachePolicy = .reloadIgnoringLocalCacheData
      return made
    }
    if !UserDefaults.standard.bool(forKey: Self.done) {
      URLCache.shared.removeAllCachedResponses()
      UserDefaults.standard.set(true, forKey: Self.done)
    }
    return true
  }
}
