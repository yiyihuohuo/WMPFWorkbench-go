App({
  globalData: { visits: 0, count: 0 },
  onLaunch(options) {
    this.globalData.entry = options.path
  }
})
