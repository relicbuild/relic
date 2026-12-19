export default defineAppConfig({
  // true in the build the server embeds, which adds the dashboard.
  relic: {
    dashboard: false
  },
  ui: {
    colors: {
      primary: 'green',
      neutral: 'slate'
    },
    prose: {
      code: {
        base: 'wrap-anywhere'
      },
      codeIcon: {
        env: 'i-lucide-file-cog',
        json: 'i-lucide-file-braces',
        vars: 'i-lucide-file-cog',
        xml: 'i-lucide-file-code',
        yaml: 'i-lucide-file-code'
      },
      collapsible: {
        slots: {
          triggerLabel: 'text-start whitespace-normal'
        }
      }
    },
    select: {
      slots: {
        placeholder: 'truncate text-muted'
      }
    },
    selectMenu: {
      slots: {
        placeholder: 'truncate text-muted'
      }
    }
  }
})
