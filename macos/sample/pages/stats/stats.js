const counter = require('../../utils/counter')

Page({
  data: { count: 0, visits: 0, shown: 0 },
  onShow() {
    const { count, visits } = getApp().globalData
    this.setData({ count, visits, shown: counter.next(this.data.shown) })
  },
  showCounter() {
    wx.switchTab({ url: '/pages/index/index' })
  }
})
