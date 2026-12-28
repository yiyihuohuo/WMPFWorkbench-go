Page({
  data: { count: 0, depth: 0 },
  onLoad(query) {
    getApp().globalData.visits++
    this.setData({ count: Number(query.count || 0), depth: getCurrentPages().length })
  },
  back() {
    if (getCurrentPages().length > 1) wx.navigateBack()
    else wx.switchTab({ url: '/pages/index/index' })
  }
})
