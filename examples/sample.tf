variable "ami_id" {
  type    = string
  default = "ami-0aaaaaaaaaaaaaaaa"
}

locals {
  prefix = "acme"
}

# Web server. Instance size is managed here.
resource "aws_instance" "web" {
  ami           = var.ami_id # expression: will be skipped
  instance_type = "t3.micro" # drifted to t3.small in console

  vpc_security_group_ids = ["sg-0111"]

  root_block_device {
    volume_size = 8
  }

  tags = {
    Name = "web"
    Env  = "dev"
  }
}

# Workers use count, so they are out of scope for auto-fix.
resource "aws_instance" "workers" {
  count         = 2
  ami           = var.ami_id
  instance_type = "t3.micro"
}

resource "aws_s3_bucket" "logs" {
  bucket        = "${local.prefix}-logs"
  force_destroy = false
}

resource "aws_db_instance" "main" {
  identifier        = "acme-db"
  allocated_storage = 20
  password          = "change-me" # sensitive: never written by tf-keel
  port              = 5432
}
