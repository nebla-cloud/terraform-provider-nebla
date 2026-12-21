data "nebla_images" "all" {}

output "images" {
  value = data.nebla_images.all.images[*].name
}
