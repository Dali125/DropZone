project('dropzone-linux', 'c',
  version: '1.0.0',
  default_options: ['c_std=c11', 'warning_level=2'])

gtk4_dep = dependency('gtk4', version: '>= 4.10')
adw_dep = dependency('libadwaita-1', version: '>= 1.4')
gio_unix_dep = dependency('gio-unix-2.0')
json_dep = dependency('json-glib-1.0')

executable('dropzone-ui',
  sources: ['src/main.c', 'src/ipc_client.c'],
  dependencies: [gtk4_dep, adw_dep, gio_unix_dep, json_dep],
  install: true)

install_data('data/com.dropzone.DropZone.desktop',
  install_dir: join_paths(get_option('datadir'), 'applications'))

foreach sz : ['128x128', '256x256', '512x512']
  install_data('data/icons/hicolor/' + sz + '/apps/com.dropzone.DropZone.png',
    install_dir: join_paths(get_option('datadir'), 'icons/hicolor', sz, 'apps'))
endforeach
