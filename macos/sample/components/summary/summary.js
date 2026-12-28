Component({
  properties: { count: Number, visits: Number, shown: Number },
  methods: {
    returnToCounter() {
      this.triggerEvent('back')
    }
  }
})
