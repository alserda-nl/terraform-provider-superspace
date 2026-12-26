terraform {
  required_providers {
    superspace = {
      source = "alserda-nl/superspace"
    }
  }
}

# Left out, the key is read from SUPERSPACE_API_KEY.
provider "superspace" {
  api_key = var.superspace_api_key
}

# Ephemeral, so a saved plan file holds no key either.
variable "superspace_api_key" {
  type      = string
  sensitive = true
  ephemeral = true
}
