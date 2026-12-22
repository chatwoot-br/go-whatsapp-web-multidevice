export default {
    name: 'AppLogout',
    methods: {
        async handleSubmit() {
            try {
                showLogoutResult(await this.submitApi())

                // fetch devices
                this.$emit('reload-devices')
            } catch (err) {
                showErrorInfo(err)
            }
        },

        async submitApi() {
            try {
                const response = await http.get(`app/logout`)
                return response.data
            } catch (error) {
                if (error.response) {
                    throw Error(error.response.data.message)
                }
                throw Error(error.message)
            }

        }
    },
    template: `
    <div class="green card" @click="handleSubmit" style="cursor: pointer">
        <div class="content">
            <a class="ui teal right ribbon label">App</a>
            <div class="header">Logout</div>
            <div class="description">
                Log out of WhatsApp and delete this device's session, chats and messages from this server
            </div>
        </div>
    </div>
    `
}