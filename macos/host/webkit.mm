#import <WebKit/WebKit.h>
#include "preview_bridge.h"

// The compiled document is the only permitted navigation. Only the bounded
// observation message handler is exposed (no URL, filesystem or profile APIs).
@interface LocalPage : NSObject <WKNavigationDelegate, WKScriptMessageHandler>
@property(nonatomic) BOOL started;
@property(nonatomic) BOOL loaded;
@property(nonatomic) PreviewBridge *bridge;
@end

@implementation LocalPage
- (void)userContentController:(WKUserContentController *)controller
      didReceiveScriptMessage:(WKScriptMessage *)message {
  if (!self.bridge || ![message.body isKindOfClass:NSDictionary.class]) return;
  NSDictionary *dict = (NSDictionary *)message.body;
  NSNumber *seqNum = [dict[@"seq"] isKindOfClass:NSNumber.class] ? dict[@"seq"] : nil;
  NSString *data = [dict[@"data"] isKindOfClass:NSString.class] ? dict[@"data"] : nil;
  if (!seqNum || !data.length) return;
  self.bridge->receiveDirect(seqNum.intValue, data.UTF8String);
}
- (void)webView:(WKWebView *)view decidePolicyForNavigationAction:(WKNavigationAction *)action
    decisionHandler:(void (^)(WKNavigationActionPolicy))decide {
  BOOL allow = !self.started && action.targetFrame.mainFrame &&
      [action.request.URL.absoluteString isEqual:@"about:blank"];
  if (allow) self.started = YES;
  decide(allow ? WKNavigationActionPolicyAllow : WKNavigationActionPolicyCancel);
}
- (void)webView:(WKWebView *)view didFinishNavigation:(WKNavigation *)navigation {
  self.loaded = YES;
  puts("PREVIEW stage frame");
}
- (void)webView:(WKWebView *)view didFailNavigation:(WKNavigation *)navigation withError:(NSError *)err {
  puts("PREVIEW failure load");
  exit(2);
}
- (void)webView:(WKWebView *)view didFailProvisionalNavigation:(WKNavigation *)navigation withError:(NSError *)err {
  puts("PREVIEW failure load");
  exit(2);
}
- (void)webViewWebContentProcessDidTerminate:(WKWebView *)view {
  puts("PREVIEW failure crash");
  exit(3);
}
@end

int main() {
  @autoreleasepool {
    setbuf(stdout, nullptr);
#if defined(__arm64__)
    puts("PREVIEW arch arm64");
#elif defined(__x86_64__)
    puts("PREVIEW arch x86_64");
#endif
    NSFileHandle *source = [[NSFileHandle alloc] initWithFileDescriptor:3 closeOnDealloc:YES];
    NSData *html = [source readDataToEndOfFile];
    [source closeFile];
    if (!html.length) return 1;
    NSApplication *app = NSApplication.sharedApplication;
    [app setActivationPolicy:NSApplicationActivationPolicyAccessory];
    NSMenu *bar = [NSMenu new];
    NSMenuItem *item = [bar addItemWithTitle:@"预览" action:nil keyEquivalent:@""];
    item.submenu = [[NSMenu alloc] initWithTitle:@"预览"];
    [item.submenu addItemWithTitle:@"关闭预览" action:@selector(performClose:) keyEquivalent:@"w"];
    app.mainMenu = bar;
    NSWindow *host = [[NSWindow alloc]
        initWithContentRect:NSMakeRect(0, 0, 390, 540)
                  styleMask:NSWindowStyleMaskTitled | NSWindowStyleMaskClosable |
                            NSWindowStyleMaskResizable | NSWindowStyleMaskMiniaturizable
                    backing:NSBackingStoreBuffered defer:NO];
    host.title = @"小程序工作台 · WebKit 本地预览";
    host.contentMinSize = NSMakeSize(280, 320);
    host.releasedWhenClosed = NO;
    WKWebViewConfiguration *config = [WKWebViewConfiguration new];
    config.websiteDataStore = WKWebsiteDataStore.nonPersistentDataStore;
    config.preferences.javaScriptCanOpenWindowsAutomatically = NO;
    LocalPage *page = [LocalPage new];
    [config.userContentController addScriptMessageHandler:page name:@"workbench"];
    WKWebView *view = [[WKWebView alloc] initWithFrame:host.contentView.bounds configuration:config];
    view.navigationDelegate = page;
    host.contentView = view;
    [host center];
    [app activate];
    [host makeKeyAndOrderFront:nil];
    [host makeFirstResponder:view];
    puts("PREVIEW stage renderer");
    // WKWebView needs the sandbox network client entitlement even to
    // bootstrap on this system. Install the blocking rule before any script
    // runs, in addition to the document CSP and the navigation delegate.
    NSString *rules = @R"rules([
      {"trigger":{"url-filter":"^https?:"},"action":{"type":"block"}},
      {"trigger":{"url-filter":"^wss?:"},"action":{"type":"block"}},
      {"trigger":{"url-filter":"^ftp:"},"action":{"type":"block"}},
      {"trigger":{"url-filter":"^file:"},"action":{"type":"block"}}
    ])rules";
    [WKContentRuleListStore.defaultStore compileContentRuleListForIdentifier:@"LocalPreview"
        encodedContentRuleList:rules completionHandler:^(WKContentRuleList *list, NSError *error) {
      if (!list || error) {
        puts("PREVIEW failure rules");
        exit(5);
      }
      [view.configuration.userContentController addContentRuleList:list];
      [view loadData:html MIMEType:@"text/html" characterEncodingName:@"UTF-8"
             baseURL:[NSURL URLWithString:@"about:blank"]];
    }];
    PreviewBridge bridge{host, ^(NSString *script) {
      [view evaluateJavaScript:script completionHandler:nil];
    }, nil, view, ^(int seq) {
      [view takeSnapshotWithConfiguration:nil completionHandler:^(NSImage *image, NSError *err) {
        if (err || !image) {
          printf("PREVIEW rejected %d\n", seq);
          return;
        }
        NSData *tiff = [image TIFFRepresentation];
        NSBitmapImageRep *rep = tiff ? [NSBitmapImageRep imageRepWithData:tiff] : nil;
        NSData *png = rep ? [rep representationUsingType:NSBitmapImageFileTypePNG properties:@{}] : nil;
        if (!png.length || png.length > 2 * 1024 * 1024) {
          printf("PREVIEW rejected %d\n", seq);
          return;
        }
        NSString *b64 = [png base64EncodedStringWithOptions:0];
        printf("PREVIEW screenshot %d %s\n", seq, b64.UTF8String);
      }];
    }};
    PreviewBridge *pipe = &bridge;
    page.bridge = pipe;
    __block Metrics last;
    [NSTimer scheduledTimerWithTimeInterval:0.05 repeats:YES block:^(NSTimer *timer) {
      if (pipe->closed()) {
        puts("PREVIEW closed");
        exit(0);
      }
      NSString *title = view.title;
      if ([title isEqual:@"WorkbenchError"]) {
        puts("PREVIEW failure script");
        exit(4);
      }
      if (!page.loaded || !title.length || title.length >= 3200) return;
      if ([title hasPrefix:@"WorkbenchUI-"]) {
        pipe->receive(title.UTF8String);
        return;
      }
      Metrics m;
      if (sscanf(title.UTF8String, "Workbench-%d-%d-%d-%d-%d-%d", &m.width, &m.height, &m.clicks,
                 &m.index, &m.depth, &m.seq) == 6 && m != last && host.windowNumber > 0) {
        printf("PREVIEW ready %ld %d %d %d %d %d %d\n", (long)host.windowNumber, m.width,
               m.height, m.clicks, m.index, m.depth, m.seq);
        last = m;
      }
    }];
    [app run];
    return 0;
  }
}
