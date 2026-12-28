#import <AppKit/AppKit.h>
#include <atomic>
#include <dlfcn.h>
#include "preview_bridge.h"
#include <mutex>
#include <string>
#include "wmpf_host_interface.h"

// AppShim expects an application-specific NSWindow subclass during attachment.
@interface PreviewWindow : NSWindow
@end
@implementation PreviewWindow
- (BOOL)performKeyEquivalent:(NSEvent *)event {
  if ((event.modifierFlags & NSEventModifierFlagDeviceIndependentFlagsMask) == NSEventModifierFlagCommand &&
      [event.charactersIgnoringModifiers isEqualToString:@"w"]) {
    [self performClose:nil];
    return YES;
  }
  return [super performKeyEquivalent:event];
}
- (id)accessibilityHitTest:(NSPoint)point {
  NSView *panel = self.contentView.subviews.firstObject;
  NSPoint p = [self convertPointFromScreen:point];
  if (panel && NSPointInRect([panel convertPoint:p fromView:nil], panel.bounds))
    return panel;
  return [super accessibilityHitTest:point];
}
@end
@interface PreviewPanel : NSView
@end
@implementation PreviewPanel
- (BOOL)isAccessibilityElement {
  return YES;
}
- (NSString *)accessibilityRole {
  return NSAccessibilityGroupRole;
}
- (NSString *)accessibilityLabel {
  return @"小程序页面";
}
@end

struct Core final : ICoreServiceHandler {
  std::atomic_bool ready{false}, lost{false};
  void OnContextInitialized() override { ready = true; }
  void OnServiceDisconnected() override { lost = true; }
  bool OnCommonEventHappened(const char *, int32_t, const char *, unsigned int) override {
    return false;
  }
};

// Callbacks run on SDK threads. Only the main loop may touch AppKit.
struct Page final : IWebViewEventHandler {
  std::atomic<uint64_t> widget{0};
  std::atomic<int32_t> webview{0};
  std::atomic_bool loaded{false}, closed{false};
  std::atomic<const char *> failure{nullptr};
  std::mutex metricsLock;
  Metrics metrics;
  std::string fragment;
  void (^onFragment)() = nil;
  std::string takeFragment() {
    std::lock_guard guard(metricsLock);
    std::string result;
    fragment.swap(result);
    return result;
  }
  Metrics snapshot() {
    std::lock_guard guard(metricsLock);
    return metrics;
  }
  void OnWebViewCreated(int32_t idValue, HWND handle) override {
    webview = idValue;
    widget = reinterpret_cast<uintptr_t>(handle);
  }
  void OnWebViewClosed() override { closed = true; }
  bool OnLoadStart(bool, const char *) override { return false; }
  void OnLoadEnd(bool main, const char *) override {
    if (main)
      loaded = true;
  }
  void OnLoadError(bool, const char *, int) override { failure = "load"; }
  void OnShouldInterceptRequest(WMPFResInfo *, CallBackBuffer &, CallBackBuffer &) override {}
  void OnTitleChange(const char *, const char *title) override {
    if (title && !strncmp(title, "WorkbenchUI-", 12) && strlen(title) < 3200) {
      void (^cb)() = nil;
      {
        std::lock_guard guard(metricsLock);
        fragment = title;
        cb = onFragment;
      }
      if (cb) dispatch_async(dispatch_get_main_queue(), cb);
      return;
    }
    Metrics next;
    if (title && sscanf(title, "Workbench-%d-%d-%d-%d-%d-%d", &next.width, &next.height,
                        &next.clicks, &next.index, &next.depth, &next.seq) == 6) {
      std::lock_guard guard(metricsLock);
      metrics = next;
    }
    if (title && !strcmp(title, "WorkbenchError"))
      failure = "script";
  }
  void OnAddressChanged(bool, const char *) override {}
  void OnNavigateStateChange(bool, bool) override {}
  void OnSetFullScreen(bool) override {}
  bool OnBeforePopup(bool, const char *) override { return true; }
  bool OnShouldOverrideUrlLoading(bool, const char *url) override {
    return !url || strncmp(url, "data:text/html;", 15) != 0;
  }
  bool OnGetProtocolExecutionAllow(const char *) override { return false; }
  void OnBeforeContextMenu(int, int[], int &size) override { size = 0; }
  void OnContextMenuCommand(int, const char *) override {}
  bool OnCefKeyEvent(bool, int32_t) override { return false; }
  void OnRenderProcessGone(int32_t) override { failure = "crash"; }
  void MMV8CallNative(int, const char *, CallBackBuffer &) override {}
  bool OnCanAcessFile(const char *) override { return false; }
  bool OnCommonEventHappened(const char *, int32_t, const char *, unsigned int) override { return false; }
};

// wmpf_host.proto 2.4.4, LaunchConfig.app_id (field 1, length-delimited).
// The diagnostic can only ask about the built-in visitor sample. It accepts
// no launch parameters, credentials or response text from the UI.
static constexpr char sampleID[] = "touristappid";
static constexpr char sampleConfig[] = "\x0a\x0c" "touristappid";
static_assert(sizeof(sampleID) - 1 == 12 && sizeof(sampleConfig) == sizeof(sampleID) + 2);
static std::atomic<int> sampleRequest{0};
static void sampleResult(const char *appID, int code, const char *) {
  int seq = sampleRequest.exchange(-1);
  if (seq <= 0) return;
  if (appID && !strcmp(appID, sampleID))
    printf("PREVIEW sample %d %d\n", seq, code);
  else
    printf("PREVIEW rejected %d\n", seq);
}

static uint32_t detectWeChatClientVersion(const char *libPath) {
  constexpr uint32_t kFallbackVersion = 0x18040202; // Mac WeChat 4.2.2
  NSMutableArray<NSString *> *candidates = [NSMutableArray array];
  if (libPath && *libPath) {
    NSString *cur = [[NSString stringWithUTF8String:libPath] stringByStandardizingPath];
    for (int depth = 0; depth < 12 && cur.length > 1; depth++) {
      if ([[cur lastPathComponent] isEqualToString:@"WeChat.app"]) {
        [candidates addObject:[cur stringByAppendingPathComponent:@"Contents/Info.plist"]];
        break;
      }
      cur = [cur stringByDeletingLastPathComponent];
    }
  }
  [candidates addObject:@"/Applications/WeChat.app/Contents/Info.plist"];
  for (NSString *plistPath in candidates) {
    NSDictionary *info = [NSDictionary dictionaryWithContentsOfFile:plistPath];
    NSString *ver = [info[@"CFBundleShortVersionString"] isKindOfClass:[NSString class]]
                        ? info[@"CFBundleShortVersionString"]
                        : nil;
    if (!ver.length) continue;
    unsigned int major = 0, minor = 0, patch = 0;
    if (sscanf(ver.UTF8String, "%u.%u.%u", &major, &minor, &patch) >= 2 &&
        major >= 4 && major <= 255 && minor <= 255 && patch <= 255) {
      return 0x18000000u | (major << 16) | (minor << 8) | patch;
    }
  }
  return kFallbackVersion;
}

#include "release.h"

int main(int argc, char **argv) {
  @autoreleasepool {
    bool loginOnly = argc == 4 && !strcmp(argv[3], "login-check");
    bool warmRelease = argc == 4 && !strcmp(argv[3], "release-warm");
    bool online = loginOnly || warmRelease || (argc == 4 && !strcmp(argv[3], "release"));
    if (argc != 3 && !online)
      return 1;
    setbuf(stdout, nullptr);
#if defined(__arm64__)
    puts("PREVIEW arch arm64");
#elif defined(__x86_64__)
    puts("PREVIEW arch x86_64");
#endif
    puts("PREVIEW stage framework");
    auto *lib = dlopen(argv[1], RTLD_NOW | RTLD_LOCAL | RTLD_FIRST);
    if (!lib)
      return 2;
    auto xweb = reinterpret_cast<decltype(&GetXwebVersion)>(dlsym(lib, "GetXwebVersion"));
    auto publicLib = reinterpret_cast<decltype(&GetAppletPublicLibVersion)>(dlsym(lib, "GetAppletPublicLibVersion"));
    if (xweb && publicLib) printf("PREVIEW versions %d %d\n", xweb(), publicLib());
    NSApplication *app = NSApplication.sharedApplication;
    // In formal release mode WeChatAppEx owns its own standalone window and
    // PreviewHost has no UI. Using Prohibited policy + disabling AppShim stops
    // WeChatAppEx/AppShim from bouncing frontmost focus back to the windowless
    // PreviewHost 19ms after every mouseDown (which swallowed clicks).
    [app setActivationPolicy:online ? NSApplicationActivationPolicyProhibited
                                    : NSApplicationActivationPolicyAccessory];
    // Prevent macOS App Nap and timer coalescing from throttling WMPF input/IPC.
    id<NSObject> latencyActivity = [NSProcessInfo.processInfo
        beginActivityWithOptions:(NSActivityUserInitiatedAllowingIdleSystemSleep |
                                  NSActivityLatencyCritical)
                          reason:@"Keep WMPF mini-program host responsive"];
    (void)latencyActivity;
    NSMenu *bar = [NSMenu new];
    NSMenuItem *item = [bar addItemWithTitle:@"预览" action:nil keyEquivalent:@""];
    item.submenu = [[NSMenu alloc] initWithTitle:@"预览"];
    [item.submenu addItemWithTitle:@"关闭预览" action:@selector(performClose:) keyEquivalent:@"w"];
    app.mainMenu = bar;
    puts("PREVIEW stage shim");
    auto get = reinterpret_cast<decltype(&GetBrowsingService)>(dlsym(lib, "GetBrowsingService"));
    auto *svc = get ? get() : nullptr;
    if (!svc)
      return 3;
    IAppShimManager *shim = nullptr;
    if (!online) {
      void *ptr = nullptr;
      if (svc->QueryInterface("IAppShimManager", &ptr) || !ptr)
        return 3;
      shim = static_cast<IAppShimManager *>(ptr);
    }
    puts("PREVIEW stage bundle");
    NSBundle *bundle = NSBundle.mainBundle;
    NSString *framework = [bundle.bundlePath
        stringByAppendingPathComponent:
            @"Contents/MacOS/WeChatAppEx.app/Contents/Frameworks/WeChatAppEx Framework.framework"];
    if (![NSBundle bundleWithPath:framework])
      return 4;
    NSWindow *host = nil;
    std::string url;
    if (!online) {
      NSData *html = [NSData dataWithContentsOfFile:[bundle pathForResource:@"page" ofType:@"html"]];
      if (!html.length)
        return 5;
      url = "data:text/html;charset=utf-8;base64,";
      url += [html base64EncodedStringWithOptions:0].UTF8String;
      host = [[PreviewWindow alloc]
          initWithContentRect:NSMakeRect(0, 0, 390, 540)
                    styleMask:NSWindowStyleMaskTitled | NSWindowStyleMaskClosable |
                              NSWindowStyleMaskResizable | NSWindowStyleMaskMiniaturizable
                      backing:NSBackingStoreBuffered
                        defer:NO];
      host.title = @"小程序工作台 · 本地预览";
      host.contentMinSize = NSMakeSize(280, 320);
      host.releasedWhenClosed = NO;
      NSView *panel = [[PreviewPanel alloc] initWithFrame:host.contentView.bounds];
      panel.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
      panel.wantsLayer = YES;
      [host.contentView addSubview:panel];
      [host center];
      [host makeKeyAndOrderFront:nil];
    }
    NSFileManager *fm = NSFileManager.defaultManager;
    // Formal release sessions reuse a persistent per-sandbox profile inside
    // PreviewHost's own container so V8 bytecode cache, HTTP/audio/image disk
    // cache and downloaded subpackages survive across runs. Local preview and
    // login-check remain strictly ephemeral (preview-<pid>).
    NSString *rootName = (online && !loginOnly)
                             ? @"release-profile"
                             : [NSString stringWithFormat:@"preview-%d", getpid()];
    NSString *root = [NSTemporaryDirectory() stringByAppendingPathComponent:rootName];
    if (![fm createDirectoryAtPath:root withIntermediateDirectories:YES attributes:nil error:nil] ||
        ![fm changeCurrentDirectoryPath:root])
      return 6;
    uint32_t clientVersion = detectWeChatClientVersion(argv[1]);
    NSMutableDictionary *cfg = [@{
      @"product-id" : @3000,
      // Derive from local WeChat.app CFBundleShortVersionString (fallback 0x18040202);
      // omitting client_version or using Windows 3.7.6 triggers LaunchApplet 301.
      @"client_version" : @(clientVersion),
      @"enable-applet-v3" : @YES,
      @"wmpf_root_dir" : root,
      @"max-retry-count" : @0,
      // Disable the extra idle preload-6 Chromium renderer (~155MB RSS) to cut
      // memory pressure and swap thrashing on 16GB Macs.
      @"no-preload" : @YES,
      @"log-level" : @3
    } mutableCopy];
    if (!online) {
      // AppShim embedding is only for local preview's CreateWebView2 host window.
      // Enabling it in release mode makes WeChatAppEx bounce frontmost focus back
      // to PreviewHost on every click.
      cfg[@"appshim-flags"] = @"1";
    }
    NSData *json = [NSJSONSerialization dataWithJSONObject:cfg options:0 error:nil];
    std::string config((const char *)json.bytes, json.length);
    Core core;
    Page page;
    Core *c = &core;
    Page *p = &page;
    if (shim) {
      puts("PREVIEW stage shim");
      shim->Initialize();
    }
    puts("PREVIEW stage core");
    if (svc->InitilizeBrowsingCore(config.c_str(), argv[2], c) != 0)
      return 7;
    puts("PREVIEW stage context");

    if (online) return release::run(svc, c, loginOnly, warmRelease);
    NSView *panel = host.contentView.subviews.firstObject;
    __block NSView *content = nil;
    __block NSWindow *source = nil;
    __block bool requested = false, receivedWidget = false, reportedLoad = false;
    __block int missingFrameTicks = 0;
    __block RECT frame = {0, 0, 390, 540};
    __block Metrics last;
    __block IWebViewManager2 *views = nullptr;
    __block IAppletManagerV3 *applets = nullptr;
    PreviewBridge bridge{host, ^(NSString *script) {
      if (views) views->ExecuteJavaScript(p->webview.load(), script.UTF8String);
    }, ^(int seq) {
        if (!applets || !content || seq <= 0 || sampleRequest.load() != 0) {
          printf("PREVIEW rejected %d\n", seq);
          return;
        }
        sampleRequest = seq;
        applets->LaunchApplet(sampleID, sampleConfig, sizeof(sampleConfig) - 1, sampleResult);
    }, nil, ^(int seq) {
      NSView *v = host.contentView;
      if (!v || NSIsEmptyRect(v.bounds)) {
        printf("PREVIEW rejected %d\n", seq);
        return;
      }
      NSBitmapImageRep *rep = [v bitmapImageRepForCachingDisplayInRect:v.bounds];
      if (!rep) {
        printf("PREVIEW rejected %d\n", seq);
        return;
      }
      [v cacheDisplayInRect:v.bounds toBitmapImageRep:rep];
      NSData *png = [rep representationUsingType:NSBitmapImageFileTypePNG properties:@{}];
      if (!png.length || png.length > 2 * 1024 * 1024) {
        printf("PREVIEW rejected %d\n", seq);
        return;
      }
      NSString *b64 = [png base64EncodedStringWithOptions:0];
      printf("PREVIEW screenshot %d %s\n", seq, b64.UTF8String);
    }};
    PreviewBridge *pipe = &bridge;
    {
      std::lock_guard guard(p->metricsLock);
      p->onFragment = ^{
        if (pipe->taskSeq) pipe->receive(p->takeFragment());
      };
    }
    auto tick = ^(NSTimer *timer) {
      if (pipe->closed() || p->closed || c->lost || p->failure.load()) {
        [timer invalidate];
        const char *failure = p->failure.load();
        if (!failure && c->lost) failure = "disconnected";
        if (failure) printf("PREVIEW failure %s\n", failure);
        svc->UninitializeBrowsingCore();
        if (!failure)
          puts("PREVIEW closed");
        exit(failure ? 8 : 0);
      }
      if (!requested && c->ready) {
        requested = true;
        puts("PREVIEW stage applet");
        void *applet = nullptr;
        const bool available = svc->QueryInterface("IAppletManagerV3", &applet) == 0 && applet;
        if (available) applets = static_cast<IAppletManagerV3 *>(applet);
        printf("PREVIEW applet %d\n", available ? 1 : 0);
        // Only the login enum for this transient host crosses the pipe.
        // Do not auto-login or use the desktop WeChat profile.
        void *auth = nullptr;
        if (svc->QueryInterface("IILinkAuthManager", &auth) == 0 && auth) {
          static_cast<IILinkAuthManager *>(auth)->GetUserInfo(
              [](int32_t state, uint32_t, uint64_t, int32_t, void *) {
                printf("PREVIEW login %d\n", state);
              }, nullptr);
        }
        puts("PREVIEW stage widget");
        void *manager = nullptr;
        if (svc->QueryInterface("IWebViewManager2", &manager) || !manager) {
          p->failure = "webview";
          return;
        }
        constexpr char options[] = R"({"is_embedded_window":true})";
        views = static_cast<IWebViewManager2 *>(manager);
        views->CreateWebView2(
            (__bridge void *)host, url.c_str(), &frame, options, sizeof(options) - 1, p);
      }
      uint64_t idValue = p->widget.load();
      if (!idValue)
        return;
      if (!receivedWidget) {
        receivedWidget = true;
        puts("PREVIEW stage attach");
      }
      if (!content) {
        source = shim->GetNSWindowFromNativeWidgetId(idValue);
        NSView *v = shim->GetContentViewFromNativeWidgetId(idValue);
        if (!source || !v || source == host || v.window != source || source.contentView != v)
          return;
        content = v;
        pipe->content = v;
        source.contentView = nil;
        [panel addSubview:content];
        content.frame = panel.bounds;
        content.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
        [NSApp activate];
        [host makeKeyAndOrderFront:nil];
        [host makeFirstResponder:content];
        puts("PREVIEW stage renderer");
      }
      if (!reportedLoad && p->loaded) {
        reportedLoad = true;
        puts("PREVIEW stage frame");
      }
      if (pipe->taskSeq) pipe->receive(p->takeFragment());
      const Metrics m = p->snapshot();
      if (p->loaded && views && !last.width && (m.width <= 0 || m.height <= 0) &&
          ++missingFrameTicks % 20 == 0) {
        views->ExecuteJavaScript(p->webview.load(), "window.__workbenchSyncFrame?.()");
      }
      if (p->loaded && m.width > 0 && m.height > 0 && m != last) {
        if (content.window != host || content.superview != panel ||
            shim->GetContentViewFromNativeWidgetId(idValue) != content) {
          p->failure = "detached";
          return;
        }
        printf("PREVIEW ready %llu %d %d %d %d %d %d\n", (unsigned long long)idValue, m.width,
               m.height, m.clicks, m.index, m.depth, m.seq);
        last = m;
      }
    };
    [NSTimer scheduledTimerWithTimeInterval:0.05 repeats:YES block:tick];
    [app run];
    return 0;
  }
}
