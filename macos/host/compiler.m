#import <Foundation/Foundation.h>
#import <JavaScriptCore/JavaScriptCore.h>

// Only evaluate bundled compiler code. Project files arrive as JSON data on stdin.
// No filesystem or application APIs are exposed to the JavaScript context.
int main(int argc, char **argv) {
  @autoreleasepool {
    NSString *base = [NSProcessInfo.processInfo.arguments.firstObject stringByDeletingLastPathComponent];
    NSString *(^read)(NSString *) = ^NSString *(NSString *name) {
      return [NSString stringWithContentsOfFile:[base stringByAppendingPathComponent:name]
                                       encoding:NSUTF8StringEncoding error:nil];
    };
    JSContext *ctx = [JSContext new];
    ctx[@"atob"] = ^NSString *(NSString *value) {
      NSData *data = [[NSData alloc] initWithBase64EncodedString:value options:0];
      return [[NSString alloc] initWithData:data encoding:NSISOLatin1StringEncoding];
    };
    BOOL scan = argc == 2 && strcmp(argv[1], "--dependencies") == 0;
    BOOL bundleAll = argc == 2 && strcmp(argv[1], "--bundle-all") == 0;
    NSData *input = [NSFileHandle.fileHandleWithStandardInput readDataToEndOfFile];
    NSString *json = [[NSString alloc] initWithData:input encoding:NSUTF8StringEncoding];
    if (!json) return 4;

    // Dependency-only batches often contain just JS or just WXML. Avoid
    // initializing the unused parser, especially the large WASM compiler.
    BOOL needTemplates = YES, needScripts = scan || bundleAll;
    if (scan) {
      NSDictionary *batch = [NSJSONSerialization JSONObjectWithData:input options:0 error:nil];
      if (![batch isKindOfClass:NSDictionary.class] ||
          ![batch[@"Templates"] isKindOfClass:NSDictionary.class] ||
          ![batch[@"Scripts"] isKindOfClass:NSDictionary.class]) return 4;
      needTemplates = [batch[@"Templates"] count] != 0;
      needScripts = [batch[@"Scripts"] count] != 0;
    }
    NSMutableArray *scripts = [NSMutableArray array];
    if (needTemplates) [scripts addObjectsFromArray:@[@"encoding.js", @"template-compiler.js"]];
    [scripts addObject:@"compile.js"];
    if (needScripts) [scripts addObject:@"acorn.js"];
    for (NSString *name in scripts) {
      NSString *script = read(name);
      if (!script) return 2;
      if ([name isEqualToString:@"template-compiler.js"]) {
        // The pinned loader materializes ~2M single-character values before
        // copying its WASM. Decode directly into bytes; a different upstream
        // loader keeps its original code. Never transform project input.
        script = [script stringByReplacingOccurrencesOfString:
          @"Uint8Array.from(atob(wasmB64), (c) => c.charCodeAt(0))"
          withString:@"(typeof Uint8Array.fromBase64 === 'function' ? Uint8Array.fromBase64(wasmB64) : "
                      "((s) => { const b = new Uint8Array(s.length); "
                      "for (let i = 0; i < s.length; i++) b[i] = s.charCodeAt(i); return b })(atob(wasmB64)))"
          options:NSLiteralSearch range:NSMakeRange(0, script.length)];
      }
      [ctx evaluateScript:script];
      if (ctx.exception) {
        fprintf(stderr, "%s: %s\n", name.UTF8String, ctx.exception.toString.UTF8String);
        return 3;
      }
    }
    JSValue *result;
    if (scan) {
      result = [ctx[@"dependencies"] callWithArguments:@[json]];
    } else if (bundleAll) {
      // Single-invocation mode: input is {"batch":..., "project":...}.
      // If dependency scan finds no local requires/templates, compile in-process
      // in the exact same JSContext, avoiding a second TemplateCompiler spawn.
      NSDictionary *envelope = [NSJSONSerialization JSONObjectWithData:input options:0 error:nil];
      if (![envelope isKindOfClass:NSDictionary.class] || !envelope[@"batch"] || !envelope[@"project"]) return 4;
      NSData *batchData = [NSJSONSerialization dataWithJSONObject:envelope[@"batch"] options:0 error:nil];
      NSString *batchJSON = batchData ? [[NSString alloc] initWithData:batchData encoding:NSUTF8StringEncoding] : nil;
      if (!batchJSON) return 4;
      JSValue *depsVal = [ctx[@"dependencies"] callWithArguments:@[batchJSON]];
      if (ctx.exception || !depsVal.isString) return 5;
      NSData *depsData = [depsVal.toString dataUsingEncoding:NSUTF8StringEncoding];
      NSDictionary *depsObj = depsData ? [NSJSONSerialization JSONObjectWithData:depsData options:0 error:nil] : nil;
      BOOL hasRefs = NO;
      for (NSString *bucket in @[@"Scripts", @"Templates"]) {
        NSDictionary *map = [depsObj[bucket] isKindOfClass:NSDictionary.class] ? depsObj[bucket] : nil;
        for (id key in map) {
          NSArray *arr = [map[key] isKindOfClass:NSArray.class] ? map[key] : nil;
          if (arr.count > 0) { hasRefs = YES; break; }
        }
        if (hasRefs) break;
      }
      NSDictionary *outDict = nil;
      if (!hasRefs) {
        NSData *projData = [NSJSONSerialization dataWithJSONObject:envelope[@"project"] options:0 error:nil];
        NSString *projJSON = projData ? [[NSString alloc] initWithData:projData encoding:NSUTF8StringEncoding] : nil;
        NSString *engine = read(@"engine.js"), *adapter = read(@"adapter.js"), *runtime = read(@"page-runtime.js");
        if (!projJSON || !engine || !adapter || !runtime) return 4;
        JSValue *htmlVal = [ctx[@"compileProject"] callWithArguments:@[projJSON, engine, adapter, runtime]];
        if (ctx.exception || !htmlVal.isString) return 5;
        outDict = @{@"compiled": @YES, @"html": htmlVal.toString};
      } else {
        outDict = @{@"compiled": @NO, @"dependencies": depsObj ?: @{}};
      }
      NSData *outData = [NSJSONSerialization dataWithJSONObject:outDict options:0 error:nil];
      if (!outData) return 6;
      [NSFileHandle.fileHandleWithStandardOutput writeData:outData];
      return 0;
    } else {
      NSString *engine = read(@"engine.js"), *adapter = read(@"adapter.js"), *runtime = read(@"page-runtime.js");
      if (!engine || !adapter || !runtime) return 4;
      result = [ctx[@"compileProject"] callWithArguments:@[json, engine, adapter, runtime]];
    }
    if (ctx.exception) {
      fprintf(stderr, "%s\n", ctx.exception.toString.UTF8String);
      return 5;
    }
    if (!result.isString) return 6;
    [NSFileHandle.fileHandleWithStandardOutput writeData:[result.toString dataUsingEncoding:NSUTF8StringEncoding]];
    return 0;
  }
}
