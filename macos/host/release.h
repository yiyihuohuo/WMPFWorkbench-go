#pragma once
#import <CoreGraphics/CoreGraphics.h>
#include <cerrno>
#include <csignal>
#include <iostream>
#include <unistd.h>

// The release process never loads preview HTML or the automation bridge.
// Only SDK status codes and a fixed set of event names leave the host.
namespace release {
static pid_t findVisibleWindowOwner() {
  for (NSWindow *window in NSApp.windows) {
    if (window.visible && window.canBecomeKeyWindow && window.contentView &&
        window.frame.size.width > 100 && window.frame.size.height > 100) {
      return getpid();
    }
  }
  const pid_t selfGroup = getpgrp();
  NSArray *windows = CFBridgingRelease(
      CGWindowListCopyWindowInfo(kCGWindowListOptionOnScreenOnly, kCGNullWindowID));
  for (NSDictionary *info in windows) {
    NSNumber *ownerNum = info[(__bridge NSString *)kCGWindowOwnerPID];
    NSNumber *layerNum = info[(__bridge NSString *)kCGWindowLayer];
    NSDictionary *boundsDict = info[(__bridge NSString *)kCGWindowBounds];
    if (!ownerNum || !layerNum || !boundsDict || layerNum.intValue != 0)
      continue;
    pid_t owner = (pid_t)ownerNum.intValue;
    if (owner <= 1 || getpgid(owner) != selfGroup)
      continue;
    CGRect bounds = CGRectZero;
    if (CGRectMakeWithDictionaryRepresentation((__bridge CFDictionaryRef)boundsDict, &bounds) &&
        bounds.size.width > 100 && bounds.size.height > 100) {
      return owner;
    }
  }
  return 0;
}
static bool hasProcessGroupWindowAll(pid_t selfGroup) {
  for (NSWindow *window in NSApp.windows) {
    if (window.contentView && window.frame.size.width > 100 && window.frame.size.height > 100) {
      return true;
    }
  }
  NSArray *windows = CFBridgingRelease(
      CGWindowListCopyWindowInfo(kCGWindowListOptionAll, kCGNullWindowID));
  for (NSDictionary *info in windows) {
    NSNumber *ownerNum = info[(__bridge NSString *)kCGWindowOwnerPID];
    NSNumber *layerNum = info[(__bridge NSString *)kCGWindowLayer];
    NSDictionary *boundsDict = info[(__bridge NSString *)kCGWindowBounds];
    if (!ownerNum || !layerNum || !boundsDict || layerNum.intValue != 0)
      continue;
    pid_t owner = (pid_t)ownerNum.intValue;
    if (owner <= 1 || getpgid(owner) != selfGroup)
      continue;
    CGRect bounds = CGRectZero;
    if (CGRectMakeWithDictionaryRepresentation((__bridge CFDictionaryRef)boundsDict, &bounds) &&
        bounds.size.width > 100 && bounds.size.height > 100) {
      return true;
    }
  }
  return false;
}
static std::string target;
static std::atomic_bool closed{false};
static bool event(const char *name, const char *, size_t, int) {
  if (name && (!strcmp(name, "OnAppletClosed") || !strcmp(name, "onAppletClosed") ||
               !strcmp(name, "OnAppletClosedEvent")))
    closed = true;
  return false;
}
static void result(const char *id, int code, const char *) {
  if (!id || target != id) { puts("RELEASE mismatch"); return; }
  printf("RELEASE launch %d\n", code);
}
static bool readFrame(std::string &dst, size_t limit) {
  uint8_t bytes[4];
  if (!std::cin.read(reinterpret_cast<char *>(bytes), 4)) return false;
  uint32_t n = 0;
  for (auto b : bytes) n = (n << 8) | b;
  if (!n || n > limit) return false;
  dst.resize(n);
  return bool(std::cin.read(dst.data(), n));
}
static int run(IBrowsingService *svc, Core *core, bool loginOnly, bool warm) {
  __block IAppletManagerV3 *manager = nullptr;
  __block IILinkAuthManager *authManager = nullptr;
  __block bool loginStarted = false, launched = false, visible = false, checked = false;
  __block pid_t appletOwner = 0;
  __block int ownerCheckTicks = 0, windowCheckTicks = 0, missingWindowTicks = 0;
  static std::string ticket, config;
  static std::atomic_bool authenticated{false};
  auto shutdownHost = ^(NSTimer *timer, bool lost) {
    [timer invalidate];
    if (manager && launched && !closed && !lost) manager->CloseApplet(target.c_str());
    puts(lost ? "RELEASE disconnected" : "RELEASE closed");
    svc->UninitializeBrowsingCore();
    exit(0);
  };
  auto tick = ^(NSTimer *timer) {
    pollfd fd{STDIN_FILENO, POLLIN, 0};
    const int input = poll(&fd, 1, 0);
    if (core->lost || (input > 0 && (fd.revents & (POLLHUP | POLLERR)))) {
      shutdownHost(timer, core->lost);
    }
    if (closed) {
      if (!warm) {
        shutdownHost(timer, false);
      }
      launched = false;
      visible = false;
      closed = false;
      appletOwner = 0;
      ownerCheckTicks = 0;
      windowCheckTicks = 0;
      missingWindowTicks = 0;
      target.clear();
      puts("RELEASE closed");
    }
    if (!core->ready) return;
    if (!manager) {
      void *auth = nullptr, *applet = nullptr;
      if (svc->QueryInterface("IAppletManagerV3", &applet) || !applet ||
          svc->QueryInterface("IILinkAuthManager", &auth) || !auth) {
        puts("RELEASE unavailable");
        exit(9);
      }
      manager = static_cast<IAppletManagerV3 *>(applet);
      manager->SetAppletEventHandler(event);
      authManager = static_cast<IILinkAuthManager *>(auth);
      puts("RELEASE waiting");
      return;
    }
    // The channel may need several network round trips to issue the grant.
    // Keep AppKit responsive until the parent has all frames in memory.
    if (!loginStarted && input > 0 && (fd.revents & POLLIN)) {
      loginStarted = true;
      if (!loginOnly && !warm && !readFrame(target, 18)) exit(10);
      if (!readFrame(ticket, 1024*1024)) exit(10);
      if (!loginOnly && !warm && !readFrame(config, 16*1024*1024)) exit(10);
      authManager->ThirdAppLogin(ticket.c_str(),
          [](int32_t, int32_t code, const char *, int, void *) {
            printf("RELEASE login %d\n", code);
            authenticated = code == 0;
          }, nullptr);
      return;
    }
    if (warm && authenticated && input > 0 && (fd.revents & POLLIN)) {
      uint8_t op = 0;
      if (!std::cin.read(reinterpret_cast<char *>(&op), 1)) {
        shutdownHost(timer, false);
      }
      if (op == 1) {
        std::string nextTarget, nextConfig;
        if (!readFrame(nextTarget, 18) || !readFrame(nextConfig, 16*1024*1024)) {
          shutdownHost(timer, false);
        }
        if (launched && !closed && !target.empty()) {
          manager->CloseApplet(target.c_str());
        }
        target = std::move(nextTarget);
        config = std::move(nextConfig);
        launched = true;
        visible = false;
        closed = false;
        appletOwner = 0;
        ownerCheckTicks = 0;
        missingWindowTicks = 0;
        manager->LaunchApplet(target.c_str(), config.data(), config.size(), result);
      } else if (op == 2) {
        if (launched && !closed && !target.empty()) {
          manager->CloseApplet(target.c_str());
        }
        launched = false;
        visible = false;
        closed = false;
        appletOwner = 0;
        ownerCheckTicks = 0;
        missingWindowTicks = 0;
        target.clear();
        puts("RELEASE closed");
      } else {
        shutdownHost(timer, false);
      }
      return;
    }
    if (loginOnly && authenticated && !checked) {
      checked = true;
      authManager->GetUserInfo(
          [](int32_t status, uint32_t, uint64_t, int32_t, void *) {
            printf("RELEASE verified %d\n", status);
          }, nullptr);
    }
    if (!loginOnly && !warm && authenticated && !launched) {
      launched = true;
      manager->LaunchApplet(target.c_str(), config.data(), config.size(), result);
    }
    if (launched && !visible) {
      if (pid_t owner = findVisibleWindowOwner(); owner > 0) {
        if (owner == getpid()) {
          [NSApp activate];
        } else if (NSRunningApplication *app =
                       [NSRunningApplication runningApplicationWithProcessIdentifier:owner]) {
          [app activateWithOptions:0];
        }
        appletOwner = owner;
        missingWindowTicks = 0;
        ownerCheckTicks = 0;
        windowCheckTicks = 0;
        puts("RELEASE visible");
        visible = true;
      }
    } else if (visible && !closed) {
      // Check process liveness every 500ms (zero WindowServer IPC), and only
      // query WindowServer every 2.5s to avoid adding compositor overhead.
      ownerCheckTicks++;
      if (ownerCheckTicks >= 5) {
        ownerCheckTicks = 0;
        if (appletOwner > 1 && appletOwner != getpid() &&
            kill(appletOwner, 0) != 0 && errno == ESRCH) {
          closed = true;
        } else if (++windowCheckTicks >= 5) {
          windowCheckTicks = 0;
          if (!hasProcessGroupWindowAll(getpgrp())) {
            missingWindowTicks++;
            if (missingWindowTicks >= 2) {
              closed = true;
            }
          } else {
            missingWindowTicks = 0;
          }
        }
      }
    }
  };
  [NSTimer scheduledTimerWithTimeInterval:0.1 repeats:YES block:tick];
  [NSApp run];
  return 0;
}
}
