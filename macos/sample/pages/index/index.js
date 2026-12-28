const counter = require('../../utils/counter')

Page({
  data: { marker: 'MAC-SMOKE-01', count: 0, visits: 0 },
  onShow() {
    this.setData({ visits: getApp().globalData.visits })
  },
  increment() {
    const count = counter.next(this.data.count)
    getApp().globalData.count = count
    this.setData({ count })
  },
  openDetail() {
    wx.navigateTo({ url: '../detail/detail?count=' + this.data.count })
  }
})
